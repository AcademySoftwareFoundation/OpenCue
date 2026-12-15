---
title: "OpenCue Maestro"
linkTitle: "OpenCue Maestro"
parent: "Developer Guide"
nav_order: 103
layout: default
date: 2026-08-28
description: >
  Design and operation of OpenCue Maestro, the whole-farm scheduler
---

# OpenCue Maestro

OpenCue Maestro is a whole-farm scheduler, gated behind `maestro.enabled`
(default **off**). It is an alternative to the legacy per-host dispatcher.
When enabled it owns dispatch and the legacy `BookingQueue` path is
suppressed. Placement decisions are made single-threaded over an in-memory
snapshot; only the plan reads run in parallel (see section 4).

The keystone of the design is that Maestro is **stateless between ticks**:
each tick re-derives its entire picture from a fresh database snapshot and keeps
no booking state across ticks — the database is the single source of truth.
Fire-and-forget launches, instant failover, and self-healing after a crash all
fall out of that one decision (see the keystone note in section 2, and section 4).

This document explains what it does, how it works, the concurrency model
that keeps it correct, how to configure it, and what is planned next.

---

## 1. Background: dispatcher vs scheduler

The legacy path is a **dispatcher**. When a host reports in, it runs
`findDispatchJobs(host)` (a heavy multi-table join) and books the first
frame that fits, in priority order, one host at a time. It never sees more
than one host at once, so it cannot reason across the farm: it cannot hold
a big machine open for a wide job that is queued, or steer a small frame
onto a small machine instead of wasting a big one.

In practice that gap has been filled outside Cuebot, by people: operators
hand-tune each layer's core request and tags ahead of time so the naive
dispatcher behaves. That works, but it means humans do most of the real
scheduling, following a hand-maintained, per-show rulebook.

A **scheduler** makes those decisions itself. It takes a snapshot of the
whole farm each cycle, scores every candidate placement by how much
capacity it would strand, holds reservations for work that would otherwise
starve, and books accordingly. That is what Maestro does.

---

## 2. Architecture: the tick loop

Maestro runs a periodic tick (`runTick` → `doTick`). Every Cuebot, leader
or not, first drains any queued frame-completions (`drainResolvedCompletions`)
and expires displaced cache-warmth, self-healing that must run regardless of who
holds the lock. A **leadership gate** follows: only the Cuebot holding the
planning lock runs the placement pipeline below. Orphaned procs are the
maintenance thread's job (`clearOrphanedProcs`), not the tick's. That pipeline:

1. **Snapshot**: read all hosts in one query (`readAllHosts`,
   `MaestroDao.getSchedulableHosts`): every host that is UP and OPEN, busy or idle. The
   minimum-idle-core cut is applied later, per group, in `planGroup`.
2. **Group**: bucket hosts by spec key `(alloc, facility, normalized_tags,
   os, has_gpu, thread_mode==ALL)` (`groupByHostSpec`). A host's own name is
   not part of its spec: a tag that names a host is a pin (§3.10), resolved
   in memory from the candidate read below.
3. **Candidate read**: one query per tick (`loadTickCandidates`,
   `MaestroDao.getCandidateRows`) for every dispatchable layer of the shows Maestro
   plans, with the job's facility and os and the layer's tag regex, plus every
   subscription. Nothing in it depends on a group.
4. **For each group:**
   1. **Candidate cut**: the group's candidates, cut from the tick's read in
      memory (`readLayerCandidatesForGroup`, `groupCandidates`): the job's
      facility and os, the group's thread mode, the layer fitting the group's
      largest host, the show subscribed to the group's allocation and under its
      burst there, and the layer's tag regex matching the group's tags (compiled
      once per distinct tag string, remembered per group for the tick); then at
      most `maestro.layer_candidates_per_group_max` of them by the
      **priority-weighted lottery** (§3.5), not a strict priority sort.
   2. **Dispatch** (`dispatchGroupWithScoring`): placement slots by lottery.
      Every slot goes first to the show with the lowest subscription tier on
      the allocation (§3.5.1), then to one of its candidates drawn with
      probability proportional to its job priority among those that can still
      place (`stampTiers`, `headWeight`, `drawSlot`); the
      winner scores every fitting host, takes the lowest score, records the
      placement and decrements the in-memory snapshot (`placeOnce`). Slots
      repeat until no candidate can place, so a lone layer takes every fitting
      host in one tick and, within a show's tier, contending layers share the
      tick in proportion to their weight. A layer planned in an earlier group enters with only its
      remaining frames (`takeTickWideRemainder`). A candidate that stays
      blocked long enough and is wide against its competitors records a
      reservation *request*.
4. **Grant reservations**: after all groups, order the requests by a
   priority-weighted lottery and reconcile each grantee's reservation count
   under the per-class and max-grantees caps (section 3.2).
5. **Commit**: read each recorded placement's frames in parallel by host
   (`planHost`, read-only), then write them in host-aligned chunks of about
   `maestro.commit_chunk_frames` frames (`commitInChunks`). Each chunk is its own
   transaction (`startFramesAndProcsBatch`), published and handed to the
   launch pool as soon as it lands. A chunk that fails is split on a host
   boundary and each half retried in its own transaction, recursively
   (`commitContained`), so only the bookings that actually fail stay WAITING
   for the next tick; everything else in the chunk lands in the same tick. One
   failed booking never aborts the tick.
6. **Sweep**: drop reservations whose layer no longer appears in any
   candidate set.

Steps 1-4 run single-threaded, so the decisions never race. The only
parallelism is in step 5's plan-phase reads (one task per host); the writes
are the chunk transactions on the planning thread, and the launches run on
the launch pool.

### The keystone: stateless between ticks

Maestro holds **no durable booking state**. Each tick rebuilds its world from
the fresh host snapshot (step 1) and the candidate read (step 3); the
only thing carried across ticks is the soft reservation map, and even that is just
a hint Maestro rebuilds from the database within a tick or two. **The database
is the single source of truth.** Three properties fall out of that one decision —
and they are why the rest of the design stays simple:

- **Fire-and-forget launches.** The launch outcome never feeds back into planning
  state, so the tick never waits on RQD. The launch queue is unbounded, so a
  committed booking is always launched; a launch lost to a crash leaves a frame
  RUNNING in the DB that RQD never received, the orphaned-proc reaper resets it and
  the *next* snapshot re-reads the corrected state. A planned shutdown drains the
  launch pool first. Launch latency never gates booking (sections 4 and 7).
- **Stateless failover.** The leader keeps only the advisory lock and the in-memory
  reservation hint. If it dies, the next Cuebot takes the lock and reconstructs an
  identical picture from the DB within a tick or two — nothing to persist, migrate,
  or replay.
- **Self-healing.** Any transient inconsistency — a partial commit, a lost launch,
  snapshot drift — is erased by the next snapshot. Failures bias toward
  *under*-booking for one tick, never over-booking or lost work.

The cost is the full host snapshot every tick (the dominant read load, section 5).
That is the deliberate trade: **pay a re-read each tick in order to own no state.**

### Operational footprint

Owning no durable state keeps Maestro small and cheap to run. It lives
**inside Cuebot** — no new deploy unit, no separate service to run or fail over,
and no new infrastructure. It is gated by a single flag
(`maestro.enabled`) and rolled back by flipping that flag off. The whole thing
is ~3,700 lines, almost all in a handful of new files (Maestro and its
helpers, this doc, and a test), with ~16 existing files lightly touched. There is nowhere to
keep live state, no process to run it, and nothing to rebuild on failover — the
database it already uses is the only state there is.

---

## 3. Components

### 3.1 Placement score (multi-resource E-PVM)

`placementScore(host, layer)`, lower is better. It is the **marginal cost**
of placing one frame on a host, under a convex potential summed over every
host and every resource dimension:

```
C        = sum_hosts sum_D  e^( used_D / total_D )
score(h) = sum_D  W_D * ( e^(after_D/total_D) - e^(before_D/total_D) )
           before_D = total_D - idle_D        (currently reserved)
           after_D  = before_D + layer.min_D  (with this frame added)
```

Legend, where `D` ranges over the resource dimensions (cores, memory, gpus,
gpu memory):

| Symbol | Meaning |
|---|---|
| `W_D` | weight of dimension `D`; configurable via `maestro.score_weight_{cores,mem,gpus,gpu_mem}`, defaults `W_CORES=1`, `W_MEM=1`, `W_GPUS=4`, `W_GPU_MEM=1` |
| `total_D` | the host's total capacity in `D` |
| `idle_D` | the host's capacity in `D` not reserved yet |
| `before_D`, `after_D` | reserved amount in `D` before / after adding this frame |
| `layer.min_D` | the layer's minimum requirement in `D` (`layerCoresMin`, `layerMemMin`, ...) |
| `C` | the farm-wide potential; `score(h)` is the marginal increase of `C` if the frame lands on host `h` |

We pick the host with the smallest score. Because the exponent is the
**utilization fraction** `used_D/total_D`, the score is dimensionless and
free of host-size bias, and the convex `e^x` makes a dimension that is
already near-full (e.g. a host with idle cores but saturated memory) cost a
great deal more to load further. Default weights (tunable via the
`maestro.score_weight_*` properties): `W_CORES=1`, `W_MEM=1`,
`W_GPUS=4`, `W_GPU_MEM=1`, cores and memory equal; GPUs weighted higher so a
GPU layer strands the least GPU capacity.

This is **E-PVM / opportunity cost** (Amir, Awerbuch, Barak, Borgström &
Keren 2000; multi-resource in Verma et al., Borg, EuroSys 2015). It is a
load-**balancing** heuristic, not bin-packing: the same frame is a smaller
fraction of a larger host, so big hosts are filled first but only until their
fraction catches up. Under a sustained backlog this drives every host toward
the **same utilization percentage**, so a 128-core host carries ~8× the
frames of a 16-core host instead of sitting idle.

**Co-locality.** The score also carries a locality bonus. The legacy reactive
path rebooked the next frame of a job onto the same proc the instant a frame
finished, keeping a job's frames together on a machine (cache coherence:
textures, geometry, KSM-shared pages, warm filesystem cache). Maestro
unbooks a completing proc instead, so to preserve that it subtracts
`maestro.locality_bonus` (default 8.0) from a host's score when the host
already runs at least one frame of the candidate's layer, read once per tick
as a host->layer affinity map (`readHostLayerAffinity`). A freed core is then
preferentially refilled by the same layer on the next tick, so a layer stays
clustered on the hosts it already occupies instead of scattering across the
farm; a multi-frame layer keeps at least one proc on its host between ticks,
so the signal persists without tracking individual completions. The bonus is
sized to outweigh the marginal stranding terms (which are ~e^util, single
digits) but it is applied AFTER fit and reservation filtering, so it can never
place a frame that does not fit or override a reservation. Disable with
`maestro.locality_enabled=false`. When a host loses its LAST proc of a
layer this live signal disappears; the cache-warmth window (§3.7) carries it
across the gap.

### 3.2 Reservations (EASY/Maui backfill)

A wide layer can be starved indefinitely by a stream of small frames: every
core that frees is grabbed by a one-core frame before enough cores ever
accumulate on a single host. The classic fix is **reservations with
backfill** (Lifka 1995, the EASY scheduler; Jackson, Snell & Clement 2001,
Maui): give the blocked wide job a future claim on a host, let that host
drain toward it, and let shorter low-priority work run on the draining host
in the meantime as long as it finishes before the host is needed.

Maestro implements this with four guards so reservations never freeze the
farm reserved-but-idle (the classic low-utilization failure mode of naive
conservative backfill):

- **Blocked-debt gate (when may a layer reserve).** Each layer carries a
  leaky bucket of net blocked time (`blockedDebtMs`): it grows while the
  layer is blocked for a reason a reservation can fix, and decays 1:1 on
  every other tick. A layer qualifies to reserve only once its debt
  reaches `reservationBlockMs` (default 5 min). Using net debt rather than a
  "continuously blocked" timer means a job that only *crawls*, winning the
  odd gap that would reset a continuous timer, still earns a reservation.
  Whether the layer is blocked comes from the same waitlist reason the stat
  line reports (`waitlistReason`, `debtAccrues`):

  | Waitlist reason | Meaning | Debt |
  |---|---|---|
  | `capacity` | idle cores in the group can't cover one frame (also the starvation case: the stream refills every freed core) | accrues |
  | `no fit` | idle cores exist but no single host fits it in cores, memory or gpu | accrues |
  | `held` | every fitting idle host is reserved for another layer | accrues (a reservation of its own targets a free host) |
  | `share` | the layer is at its own per-host share on every fitting host | decays |
  | `no license` | a FRAME-limit budget is spent, or no host the layer fits, idle or busy, can give it a HOST-limit seat | decays |
  | `limit` | job, show or folder cap | decays |

  A layer that placed this tick, or has no waiting frames, decays too. A
  layer bound to HOST limits whose seat is held by a busy fitting host still
  accrues (freed cores there would let it run), even when some idle host fits
  it but can't give it a seat: its fit is judged only on hosts it can get a
  seat on. When it reserves it
  targets only hosts it can get a seat on: hosts already holding the seat, or
  any host while seats remain. Its reservation cap still counts every fitting
  host in the group, so one seated host is not capped to zero. A host it already holds is not released if its
  seat goes away; seat counts fluctuate and releasing on them would thrash.
- **Width gate (which layers may reserve).** A reservation exists to drain a
  host for a frame that starves because **smaller competitors take freed cores
  before enough of them pile up on one host**. When cores free one at a time, a
  frame of size `c` takes them as soon as `c` are free while a frame of size
  `k` needs `k`; with `k ≫ c` the smaller frame wins almost every time. So
  width is judged against the **smallest competitor**, not against the host:

  ```
  memPerCore    = Σ memTotal / Σ coresTotal                      over the group's hosts
  width(frame)  = max(cores, memKb / memPerCore)                  core-equivalents
  stream        = waiting-frame-weighted median width of the group's other
                  candidates with waiting frames, before placement (undefined if none)
  occupant      = max(Σ busyCores, Σ busyMemKb / memPerCore) / Σ runningProcs
                  over the hosts the layer can ever fit           (undefined if no procs)
  competitor    = max(1, min of the defined ones)
  wide          = competitor defined && width(layer) >= R * competitor
  ```

  `R` is `maestro.reservation_width_ratio` (default 4). Width is in
  core-equivalents (dominant-resource sizing), so a 1-core, 64 GB frame on
  4 GB-per-core hosts is 16 wide and qualifies, while a 1-core, 1 GB frame
  is 1 wide and does not. The **stream** is what competes for the next freed
  cores; the judged layer is left out, so a wide layer's own backlog can't
  set its competitor. The **occupants** are what runs on the fitting hosts
  now, which also covers legacy-dispatched work in `managed` mode. Both are
  taken before the tick's placements, so a stream that books every waiting
  frame this tick still counts as a competitor. The **floor of one
  core-equivalent** means a layer needs at least `R` core-equivalents to be
  wide, so the narrow small-frame stream, which never needed a reservation
  because it runs the instant any core frees, can't flood the reservation
  budget. With no competitor at all, cores pile up on their own and no layer
  is wide. The gate runs only for layers that are blocked past the debt
  threshold and hold no reservation yet; a layer that already holds
  reservations keeps requesting whatever the gate says, so its own frames
  starting to run never cost it the hosts it has reserved.
- **Capacity cap.** Reservations may hold at most `reservationMaxFraction`
  (default 0.5) of the hosts that can fit the layer, and at most
  `maestro.reservation_max_grantees` (default 8) distinct layers may hold
  reservations farm-wide. So a class of machines can never be fully reserved,
  and the farm cannot deadlock on reservations.
- **Priority-weighted lottery grant (anti-starvation).** Grantees are drawn in
  the same Efraimidis-Spirakis lottery dispatch uses: each qualifying request
  keys on `random()^(1/priority)` and grants go out in descending key order
  (`sortByPriorityLottery`). High-priority work wins more often in expectation,
  but every request has a nonzero chance of leading, so a low-priority wide layer
  keeps a share of the scarce budget instead of being starved by a steady
  higher-priority stream. Combined with firm reservations (a lottery win is never
  clawed back), this is the whole liveness story; no separate rescue deadline.
- **Drain guard.** A reserved host that has not yet drained enough cores for
  its owner (`idle < owner.layerCoresMin`) refuses all backfill, even work that
  would finish in time. Otherwise backfill keeps refilling the gap the host
  is trying to open and the owner never gets in.

Backfill itself (`backfillAllows` / `backfillFits`) is the EASY no-delay
test: any non-owner frame may borrow a draining host's free cores only if its
runtime estimate (from `layer_usage`) shows it finishing before the host is
needed; a frame with no runtime history is refused, since its finish time
cannot be bounded. Borrowing never takes ownership, so higher-priority work
uses a reserved host's idle cores without ever displacing the owner.

Reservations are **firm**: `reservationAllows` lets a layer book and own a host
only when there is no reservation or it already owns it, and
`pickReservationTarget` only ever claims a free host. So once a layer holds a
host nothing takes it away, not a running frame and not another reserver, not
even a higher-priority one; higher-priority work reaches the idle cores through
backfill (above) but never seizes the host. Firmness is what makes a lottery
grant count: a reservation a higher-priority frame or reserver could claw back
would leave the wide job stranded exactly as before. A held host frees only when
the owner's own pending demand falls, and the per-class cap throttles only new
grants, so a host mid-drain is never yanked to satisfy the cap; the surplus is
shed least-drained first. `pickReservationTarget`
chooses the host likely to free soonest (fewest running procs) among hosts
that fit the layer when fully idle.

The reservation map persists across ticks. The invariant: a reserved host is
held for its owner (the highest-priority wide layer that claimed it) until it
drains and the owner runs there, or the owner's pending demand falls and it
releases the surplus; no running frame breaks that hold. The end-of-tick
sweep drops reservations (and blocked-debt) for layers that left the
dispatchable set.

This is the mechanism that retires the human-driven "save this machine for
the big job" practice.

### 3.3 Plan reads and batched commit

Maestro never writes bookings during placement; it just records the
`(host, layer)` pairings it chose and how many frames each accounted for. After
all groups, `planBookings` reads each planned layer **once**: its next waiting
frames in dispatch order, as many as every placement of it this tick added up
to (`FIND_DISPATCH_FRAMES_BY_LAYER`, a plain `ORDER BY ... LIMIT` with no host
predicate, served by the partial index `i_frame_layer_dispatch_waiting`). Each
`(host, layer)` slice then takes its disjoint sub-list of that read by offset,
and one task per host builds the procs in memory (`planHost`, no DB access,
on a small read pool). Fit, tags, thread mode, limits and caps were decided per
host in placement and are enforced again at commit, so the read needs only the
frames; a layer placed on three hundred hosts costs one query, not three
hundred scans of its waiting list. `doTick` then writes the bookings in
host-aligned chunks (`commitInChunks`), each
chunk one batched transaction (`startFramesAndProcsBatch`: batched frame UPDATE
+ proc INSERT + host UPDATE) that is launched as soon as it lands. Frames lost
to a `frame.int_version` race are dropped from the chunk and retried next tick;
a chunk whose transaction fails is bisected on host boundaries and retried, and
only the host pieces that keep failing wait the same way. The RQD launches run
on a launch pool, so a slow RQD never stalls the
tick. Each frame reserves exactly the layer's requested cores: `planHost` builds
procs with the dispatcher's thread-mode idle-core expansion (grab-idle) turned
off, so the cores committed match the cores Maestro scored and decremented.
Grab-idle would silently reserve more than planned and corrupt the snapshot;
Maestro fills hosts by planning several placements, not by one frame
ballooning to consume the box.

This keeps the *decisions* on one thread (no races) while parallelizing the part
that dominates tick time as the farm fills: the per-host reads. The writes stay
one batched, atomic commit.

### 3.4 Leader election (sticky)

Only one Cuebot may plan at a time, and leadership is **sticky**: the first
Cuebot to take the Postgres advisory lock holds it for its whole life, on a
dedicated non-pooled connection (HikariCP would reap a pooled one and silently
drop the lock). Extra Cuebots are warm **backups**, not load sharing — Maestro
is a single writer, so more Cuebots cannot speed planning, and
re-electing per tick only redid farm-wide work in N places. A standby probes
the lock each tick and takes over only when the holder's session dies
(Postgres releases the lock automatically), i.e. real failover. A new leader
starts with an empty reservation map and no persistent state to migrate;
placement resumes immediately. One caveat: the block-time bucket is in-memory
too, so after a failover reservations re-arm only as blocked layers re-accrue
`reservation_block_seconds` — over that window, not a tick or two.

Why an advisory lock and not a lease row like Cuebot's existing
`task_lock`/MaintenanceTask pattern: a lease row survives its holder's crash,
so planning would stall until the lease timed out, and shortening the lease to
compensate risks two simultaneous leaders whenever a slow tick or GC pause
outlives it. The advisory lock is released by Postgres the instant the
leader's session dies, needs no timeout tuning, is immune to clock skew
between Cuebots, and its only cost is one mostly idle connection per Cuebot.

### 3.5 Priority: a weighted lottery (rate, not rank)

The candidate cut does **not** order strictly by priority. It draws a
**priority-weighted lottery** — Efraimidis-Spirakis weighted reservoir sampling:
each eligible layer gets a random key `random() ^ (1 / max(priority, 1) ^ e)`,
where `e` is `maestro.priority_exponent` (default 1.5), and the top
`layer_candidates_per_group_max` by that key are taken (`drawByPriority`, in
memory over the tick's candidate read). Placement slots are drawn with the same
weight, `priority ^ e` (`lotteryWeight`). A layer's expected selection rate is
proportional to that weight, so **priority is a rate, not a rank.** This is the single most operator-visible change from the
legacy dispatcher, which sorted strictly by `priority DESC` and so gave every free
core to the highest-priority work until it drained — starving everything below it
while a high-priority backlog stayed full.

**What this means for operators.** Priority now buys a *share*, not dominance,
and only among work that shares a tier (§3.5.1): between shows on one allocation,
subscription size decides; priority splits a show's slice among its layers (and
among shows tied on tier). A job at priority 120 vs one at 100 in the same show
wins roughly `120^1.5/(120^1.5+100^1.5) ≈ 57%` of the contested selections, not 100%. With
equal (or zero) sizes, shows on an allocation converge to equal cores whatever
their jobs' priorities; set sizes to give shows unequal shares. Two consequences:

- **Re-spread clustered values.** If your priority numbers were calibrated for
  rank semantics they often cluster in a narrow band (e.g. 90–110). Under the
  lottery that band barely differentiates — 110 vs 90 is only a `≈1.35×` rate
  edge. To get meaningful separation, spread the values (e.g. 50 / 100 / 400).
- **It is a rate, not a guarantee.** The *realized* share of completed frames also
  depends on backlog composition: a stream with far more waiting layers is
  over-represented in the candidate pool, so it lands more selections than its
  bare priority ratio suggests, and a thin low-priority stream lands fewer. The
  firm guarantee the lottery provides is **anti-starvation** within a tier — any
  eligible layer keeps a nonzero, priority-weighted chance whenever its show
  holds the lowest tier, and never waits behind a saturating higher-priority
  backlog of its own show forever. Priorities below 1 count as 1, so priority
  0 or negative still draws the minimum nonzero share.

**Reservation granting uses the same lottery.** The scarce reservation budget is
handed out in priority-weighted lottery order too (`sortByPriorityLottery`;
§3.2), so a low-priority wide job still wins a grant now and then and is not
starved by a higher-priority stream. Reservations are firm, so a lottery win is
never clawed back.

### 3.5.1 Subscription size: the lowest tier draws first

A subscription gives a show a **size** (its guaranteed share of an allocation)
and a **burst** (its ceiling). Between shows, size decides: every placement slot
goes to the show with the lowest **tier** on the allocation, cores in use over
size (`showTier`, the database's `tier()` function), read tick-wide so this
tick's placements count. A show running nothing sorts first. A show with no
size has tier = its whole cores plus one, so it sorts above every show still
under its size, but a sized show far enough over its size can sort above it. Inside that show the
priority lottery above picks the layer. A show whose candidates can place
nothing leaves the draw and the slot goes to the next tier in the same tick, so
the rule orders work and never idles a host. Under contention shows converge to
their sizes in proportion, as on the legacy dispatcher; the SHOWTIER scenario
asserts it.

### 3.6 Limit-gated placement (application licenses)

Maestro gates placement on the same **limits** the legacy dispatcher enforces
(`limit_record` / `layer_limit` / `limit_usage` / `limit_host`), so one
counting rule governs the whole farm. A layer is bound to limits in its spec
(or auto-tagged from failures, below); the candidate query carries the bound
ids and `resolveLimitBudgets` reads every gating limit's budget once per tick
**via the legacy gate's own CTE** (`DispatchQuery.LIMIT_USAGE_CTE`): settled
usage plus the pending scan, in the limit's own unit.

An ENFORCED **FRAME** limit yields a frame budget (`max_value - usage`),
spent tick-wide as candidates book. An ENFORCED **HOST** limit yields the
holder set — the license server's reported holders union every host of ours
running a bound layer — and a seat cap: above the threshold (`soft_value`
when set, else `max_value`) only holding machines may book, and a per-limit
seat bonus packs limited work onto the fewest machines (all frames on a
seated machine share its one checkout). An in-tick gate steers placement and
a commit-time trim enforces the numbers exactly (the plan read is
limit-blind, like folder ceilings).

A limit that is ADVISORY or DISABLED, or whose external report has gone
stale past `int_report_ttl`, gets **no budget at all**: Maestro books through
it exactly as the legacy dispatcher would. Live license-server numbers reach
the limit tables through the external reporting API (see the
*Licenses and limits* developer guide and `samples/licensing/`): a reporter
feeds per-host holds into `limit_host` and its capture time into
`ts_reported`, and the settle-window pending scan keeps the two dispatchers
counting our own recent bookings identically.

A frame that exits with a status claimed by a limit's **failure rule** is
requeued WAITING **without spending a retry** (the stored status becomes
SKIP_RETRY): it hit a contended resource, not a broken frame, so a busy pool
never marches a layer to DEAD. The rule also writes the layer-level booking
backoff and, with auto-tag on, binds the layer to the limit so coverage is
learned from failures.

### 3.7 Cache warmth (windowed locality)

The live locality bonus (§3.1) prefers hosts that *currently* run the
candidate's layer, so freed cores refill with the same layer. It dies the
moment a host loses its last proc of that layer — yet the layer's locally
cached data (texture caches, NFS client caches) is still on the host's disk.
Measured over 88 minutes / 555k frame starts: 77.5% of starts landed on a
live-warm host, but once a host went dark nothing pulled the layer back, and
natural revisits died within a minute. Cold starts were 40.7%.

The fix keeps a decayed pull on vacated `(host, layer)` pairs:

    bonus = locality_bonus * (1 - foreignFrames / window)

**Age is displacement, not wall clock.** What invalidates a local cache is
other layers' frames writing their data over yours. So age is counted in
frames of *other* work booked onto the host since the layer left it:
Maestro keeps a per-host booking odometer, each warmth entry stores the
odometer reading when the layer last completed there, and the difference is
the age. A host that idles moves no odometer — its entries stay fully warm
forever, because nothing displaced them. The map is fed by the completion
drain (§4) and read only on the planning thread; the same odometer comparison
expires entries, so the map is self-cleaning and bounded by
`hosts x co-resident layers` (a few MB at worst). Added cost per tick is
linear in completions + bookings + map size; scoring pays one hash lookup per
already-evaluated (host, candidate) pair.

**Worked example.** A 32-core host runs ~12 frames at once across three
layers: A holds 6 slots, B 4, C 2, frames last a couple of minutes. While all
three co-reside, each holds the full live bonus and the warmth map is idle —
but their caches already share the disk three ways. Now C completes its last
frame here. A and B keep cycling ~10 frames per round, every one of them
foreign to C, so with the default `window = 64` C's pull dies after 6-12
minutes of this traffic — matching the physical reality that ten A/B frames
have shredded C's third of the cache. If instead the whole host drains and
idles, all three entries freeze at full pull, and the first layer to have
work again is steered straight back. A wall-clock window gets both cases
wrong: it overstates cache life on the busy host and understates it on the
idle one.

**Emergent behavior.** A returning layer competes against the *live* bonuses
of the host's current tenants, and live (full strength) always outranks
warm (decayed), so mixed hosts keep their tenants while homeless layers are
steered to hosts warm for them specifically. Over time layers acquire "home"
machines: less mixing, slower decay on those homes, stronger homes. This
never fights utilization — fit, reservations, tags and limits are all
filtered before any bonus is scored, so warmth only breaks ties among hosts
that could all take the work.

Validated in the sim (20-minute A/B at identical feed): cold starts fell
from 40.7% to 19.4%, live-warm rate rose from 80% to 90%, and refill
affinity reached ~90% (floor 15%) with POISON and the throughput gates
unaffected.

The window is a site property — your cache size over a typical frame's cache
footprint — hence the `maestro.locality_window_frames` knob (default 64,
0 disables). Known simplification: displacement counts frames, not bytes; if
production data ever shows the average too coarse, the odometer can weight
each booking by its memory reservation instead of counting 1.

**The dial.** One counter reports both localities in production:
`cue_maestro_booked_frames_locality_total{kind}`, counted in planned frames
at each booking decision from the very signals the bonus scored. `live_warm`
is locality in space (the chosen host runs the layer right now), `cache_warm`
is locality in time (the layer left the host but the warmth window still
holds), `cold` means the asset fetch is paid again. Warm kinds over the sum
is placement's cache-hit rate — the number the sim's locality watcher
measures from the outside; with the bonus off the same counter shows the
accidental rate, the A/B baseline. Like every Maestro stat it issues no
SQL: three map lookups against the tick's own snapshots.

---

### 3.8 The waitlist (what's holding frames)

Observability, not scheduling: each tick, every candidate layer that leaves the
planning loop with waiting frames lands in exactly one bucket, so the sum is the
waitlist the tick actually weighed. `flowing` = the layer booked this tick, its
backlog is moving. `capacity` = the farm is simply full (the group's idle cores
cannot cover one frame; nothing is wrong). `no fit` = idle cores exist but none
fits (slivers too small for a wide frame, or memory / gpu short): the shape
mismatch worth investigating. `limit` = a job, show or folder cap. `no license` = an enforced
limit's budget (frame tokens or machine seats) is exhausted. `held` = every fitting host is
reserved for a wide job. `share` = every fitting host already holds the layer's
per-host share (the soft cap, `maestro.layer_host_max_frac`) while other work
waits, or was planned for
the layer this tick and takes its next slice next tick. `no host` = the
layer's tags name no host at all (a stale machine list, §3.10). The buckets
reuse the why-not precedence
(`waitlistReason`), cost no extra query, and are published as the gauge
`cue_maestro_waiting_frames{reason}`. The "What's holding frames" Grafana
panel shows each BLOCKED bucket as a share of the weighed waitlist: all zero
means everything flows, and `flowing` is the empty space below 100%. The stat
line carries a `waitlist ...` section with the window's PEAK per bucket, so a
one-tick spike still shows. Two honest limits: a job the candidate query
filters out at its cap appears only on the ticks churn re-admits it (a fully
static capped job stays off the panel), and when the same layer is weighed in
several groups the last group's verdict wins. A `limit` share while cores sit
idle is the fingerprint of a drifted `job_resource.int_cores` counter.

`cue_maestro_farm_cores_busy` is the cores the running frames really use,
summed from each frame's `pcpu` in the host reports. The `CPU Utilisation`
line of the utilisation panel plots it as a share of the farm's cores
(`cue_maestro_farm_cores_total`), beside `Core Utilisation` (cores held, same
denominator): the gap between the two lines is cores booked but left idle by
their frames. `Core Utilisation` can briefly read above 100% on a full farm:
`show_cores` counts every held proc, while the farm total counts only UP, OPEN
hosts, so procs still draining off a locked or down host overshoot until they
finish.

The `no fit` bucket counts frames; its physical counterpart counts cores:
`cue_farm_health_stranded_cores` is the whole cores idle after planning that
no still-waiting candidate can buy (on every such host each candidate is
stopped by cores, memory or gpu — usually memory, eaten by co-resident
frames). Counted after the plan so cores that just sold are not blamed, and
a group with nothing waiting strands nothing: idle without demand is just
idle. Sustained growth means the farm's idle is the wrong shape for the
waiting work.

House rule for Maestro metrics: stats reuse data the tick already holds
wherever they can. The waitlist reuses the loop's own verdicts. The one
exception is `show_cores` and `running_frames`, read each tick from one
`GROUP BY` over the proc table (Maestro's shows only). An in-memory tally of
bookings minus drained completions started empty on every leader change and
never subtracted procs released outside the drain (kills, retries, lost hosts,
failed launches), so it climbed over time.

### 3.9 Memory-driven layer sizing (cores=1 means "let the system decide")

The production disease: a layer whose frames really hold 18G but book 1 core.
A few frames exhaust a host's memory and the rest of its cores sit idle but
unbookable. PSTs used to fix it with `cue-layer-man`, a script that read each
layer's largest frame rss and set its cores from a memory table; this is that
loop inside the scheduler, with the same input.

On managed shows Maestro is the only component that sizes frame memory. The
ask (`layer.int_mem_min`) is the user's: submission, filters and PSTs set it,
and Cuebot never rewrites it (no host-report ratchet, no memory optimizer, no
layer raise on an OOM). Cuebot only records facts: each frame's rss
(`frame.int_mem_max_used`), the layer's peak (`layer_mem.int_max_rss`), and a
frame's retry floor after an OOM (`frame.int_mem_retry`). Maestro turns them
into a size each tick, in `sizeFromMemory`:

| Auto memory (`layer.b_optimize`) | Layer state | Memory booked per frame |
|---|---|---|
| **On** (default) | fewer than `maestro.probe_frames` successes | `max(ask, layer_mem.int_max_rss)` |
| **On** | `probe_frames` or more successes | percentile × (1 + headroom), up or down from the ask |
| **Off** (pinned) | any | the ask, exactly |
| any | the frame's last attempt was an OOM | `max(layer memory, frame.int_mem_retry)` |

The percentile (`maestro.auto_mem_percentile`, default p90) is taken over the
rss of the layer's succeeded frames that reported one, so one or two outlier
frames among dozens drop out instead of sizing every other frame; the outlier
gets its own memory through the retry floor once it OOMs. Headroom is
`maestro.auto_mem_headroom` (default 10%). The leader caches each layer's
percentile and re-reads it, in one query for all due layers, only after more
of its frames succeeded and the cached figure is older than
`maestro.auto_mem_refresh_seconds`. One tick re-reads at most
`maestro.auto_mem_refresh_max_layers` layers (default 500), the ones with no
figure first, then the stalest, so a fresh leader's empty cache fills over a
few ticks instead of adding seconds to one. The cache keeps only the current
candidates and goes with the lock on demotion; a layer without a figure
(a fresh leader, a failed read, a layer past the cap) sizes by the early rule
until it is read.
An outlier among the first `probe_frames` successes still inflates the layer
through the early rule until enough frames succeed; that's the price of early
self-correction, and it fixes itself.

A PST pins a layer by turning Auto memory off (the Memory Optimizer flag; the
same column means "lower my memory" on legacy shows). Editing the memory never
changes the flag. A pinned layer books exactly its ask in both directions; only
a frame's retry floor can exceed it, for that frame alone. On an OOM, Cuebot
sets the frame's floor to the memory it was killed at plus the service's
increase. The floor is written by the same UPDATE that stops the frame, so no
tick can see the frame WAITING without it; stored on the frame, it reaches the
leader from any Cuebot and survives a leader change, and a success clears it.

Maestro publishes the size it books to `layer_mem.int_mem_booked` (batched,
only when the figure changes) so CueGUI shows what is reserved
(`Layer.booked_memory`, "6.2G (auto)").

Before placement, a threadable layer is sized to `round(memory /
memory-per-core)` cores, never below its ask, never past its max cores or the
group's largest host (a grant no host holds fits nowhere). This holds in every
row above, so a pinned 8G layer books 2-3 cores, not a whole host.
Non-threadable layers keep their cores. A layer tagged `manual` keeps its ask
cores, as under `cue-layer-man`. The metric defaults to each host group's own
memory-per-core (total memory over total cores), so an 18G layer sizes to 5
cores on a 3.5G-per-core farm and follows the hardware; `maestro.mem_per_core`
(KB per core) pins a studio-wide ratio instead. The size rides into
`planHost`, so the commit books exactly the shape Maestro scored.

So a layer that declares 18G books 5 cores from its first frame, the shape the
legacy dispatcher's `getCoreSpan` gives it. A layer that declares 2G and uses
18G books its first frames at the ask; the first host report raises its peak
rss, and every later launch books at 5 cores, until enough frames succeed and
the percentile takes over.

The contract for artists and service defaults: setting cores to 1 on a
threadable layer means "let the system decide". Such a layer, while no frame
has reported yet and its memory ask still sizes to 1 core, runs at most
`maestro.probe_frames` (default 8) probe frames (about one report cycle) while the farm looks at what they
really use; the first report releases it at its real size. A memory ask above
one core's share releases the probe too: the frames already hold that memory,
so leaving the cores beside them idle would strand them. An explicit ask of 2
or more cores was sized by a person and books at full speed from frame one.
A pinned layer is never probed: it books its ask. A held layer that completes a probe's worth of frames
without ever landing in a report runs too fast to sample and is released,
never starved.

Verified by the `STRANDGROW` scenario: an 18G 1-core flood that declares only
2G must show a probe of ~8 ask-sized frames, later launches at the derived
share (500 points on the sim farm), an untouched non-threadable control, and
the cores back at work. A second layer that honestly declares 18G must book
at 500 points from its first frame, with no probe. The pre-feature disease
(every frame at 1 core, ~10% core utilisation on a memory-full farm) was
demonstrated fail-first against the unmodified scheduler.

### 3.10 Pins (machine lists and local renders)

A tag that names a host is a pin, not a spec. That is how a task is sent to a
list of machines and how a local render is sent to one workstation: cuebot
tags every host with its own name at creation, and the legacy match is an OR
over the layer's tags, so a layer whose tags are host names matches exactly
those hosts. Maestro's group key strips the name (a spec says what kind of
machine, never which one), so such a layer matches no group; it is read
separately.

**The design.** A pinned layer is a candidate only on the hosts it names, and
on those hosts it obeys every other rule unchanged: its show's subscription
in that host's allocation, facility, OS, thread mode, fit, caps, reservations,
limit seats, the soft per-host cap and cache warmth. It never widens to the
host's group. A layer tagged with a spec and a name runs anywhere the spec
allows plus on the named host: it is a group candidate as well, and the
group's copy wins in that group.

**The mechanism.** Pins are resolved in memory from the tick's one candidate
read (`resolvePins`), right after it and before the groups are planned. The
spec tags are every token of every group's normalized tags, a few dozen
strings; a candidate row whose tag tokens (spaces removed, lower-cased, split
on `|`) are not all spec tags names hosts. Each token is looked up by name in
the tick's host snapshot, which holds only UP and OPEN hosts, and the host is
checked exactly as the group cut checks a group: the job's facility, its OS
list, the thread-mode rule, a host big enough for one frame, and the show's
subscription in the host's allocation under its burst. The result is one
candidate per (layer, host-spec group), each carrying its pinned hosts, filed
under the groups those hosts belong to; a machine list that spans two specs
becomes two candidates of one layer, and the tick-wide layer dedup and
backlog already handle that. Each group keeps at most
`maestro.layer_candidates_per_group_max` pins, drawn by the same priority
lottery as its other candidates. `planGroup` adds them to the group's
candidates, skipping a layer the group cut already returned. Inside
the group the pinned candidate's host scan covers its pinned hosts in the
group's idle subset and nothing else (`placeOnce`). The soft cap's yield test
asks a pinned candidate only about its own hosts (`pinsAllow`), and a pinned
reservation targets its pins.

**Visibility.** A layer none of whose names resolves, and that has no spec
tag either, waits with the reason `no host` (§3.8). Pins are host names,
matched without regard to case, as the legacy tag match (`~*`) is.

**Bound.** O(candidate rows x tag tokens) hash lookups per tick over rows
already in memory, independent of the host count, then O(pins) per pinned
candidate; pins never fracture a group. The SQL this replaced joined every
waiting layer with a non-spec tag against every schedulable host on a
predicate no index serves (layers x hosts, then a lottery over every row):
one submission wave of a few thousand layers carrying a tag no live host had
made it the whole snapshot phase, ten seconds a tick. Parity with that SQL is
held by an oracle test that keeps the old query text beside the new
resolution (`MaestroCandidateParityTests`).

**Verification.** The PIN scenario (§8) pins five layers to lists of one to
four hosts, one list spanning two specs, one with a dead name beside a real
one and one with dead names only, beside a general flood that keeps the farm
full. Every pinned frame must run on its list, each real pin must complete
frames, the group count must stay at the number of specs, and the dead pin
must show `no host`. Fail-first on the tree before this feature: the four real
pins completed 0 frames each at 100% utilisation.

**Local host assignments are not pins.** A render booked onto a workstation
through a local host assignment (`host_local`: the job spec's `<localbook>` or
"book local" from the GUI) is never Maestro's, in any mode: the assignment's
procs are booked by the `LocalDispatcher`, whose queries do not filter on
`b_scheduler_managed`. A local proc's completion therefore always takes the
legacy path, which books the proc's next frame through the `LocalDispatcher`;
it is never queued for the drain nor forwarded (§6.2), because the drain's
batched stop only clears a local proc's frame and never rebooks it, leaving the
proc idle and holding the assignment's cores. Host reports book local
assignments in every mode (§4).

## 4. Concurrency model

Maestro reasons over an in-memory snapshot while commits and external
events change the database in the background. This is safe by design.

**Single-booker invariant.** Three guards ensure nothing competes to
*consume* capacity behind Maestro's back:

1. `tickInFlight` compare-and-set, one Cuebot never overlaps its own ticks.
2. Leader advisory lock, only one Cuebot plans across the deployment.
3. In `facility` mode `maestro.enabled` suppresses the legacy `BookingQueue`
   enqueue in `HostReportHandler`; otherwise the legacy dispatcher keeps running
   but every job-selection query it books from (`FIND_SHOWS` for the all-shows
   path, `FIND_JOBS_BY_SHOW`/`FIND_JOBS_BY_GROUP` for a deeded host's preferred
   show and for redirects) excludes `b_scheduler_managed` shows, so the two never
   book the same show. That exclusion is in SQL and not behind `maestro.enabled`,
   so it also holds on the Cuebots that run with Maestro off while one Cuebot
   plans — the rollout topology where the rest only report and forward
   completions. Local host assignments are the exception: Maestro never books
   them, so a host report books a host with an active assignment through the
   `LocalDispatcher` in every mode, and only `dispatcher.turn_off_booking`
   stops it (§3.10). Local assignments are normally made on NIMBY-locked
   workstations, which the snapshot excludes, and the atomic idle-core update
   below guards the rest.

So the only things that can change host state during a tick are:

- **Maestro's own commits**: already accounted for, because Maestro
  decrements its in-memory snapshot for each decision as it makes it.
- **External frame completions**: these only *free* cores, i.e. the
  snapshot is conservative (it under-counts free capacity). Safe.

**Snapshot drift is a quality issue, not a correctness one.** The commit
treats the database as the source of truth, not the snapshot:
`startFramesAndProcsBatch` books against real current state, with two hard
guards underneath:
- the atomic host update
  `UPDATE host SET int_cores_idle = int_cores_idle - ? WHERE ... >= ?`,
  which makes physical over-booking impossible, and
- the `frame.int_version` optimistic lock, which rejects any overlapping
  frame grab. A frame that loses the version race is dropped from the batch
  (comparing affected-row counts) and stays WAITING for the next tick.

If the batch books fewer frames than Maestro estimated (a host had less
room than the snapshot, or a frame lost its version race), Maestro merely
over-decremented its in-memory copy and leaves that host slightly
under-packed for the rest of the tick. The next tick's fresh snapshot
corrects it. Failures bias toward **under-booking** (waste a little capacity
for one tick), never over-booking.

**Drift is bounded to a single tick** because the chunked commit is
synchronous on the planning thread: when the last chunk returns, the database
fully reflects this tick's bookings, so the next snapshot re-grounds on reality.
Only the RQD launches run on the launch pool, so a slow or sluggish RQD never
stalls the next tick. There is no commit worker pool and no drain barrier to
wait on; the chunk transactions are the synchronization point.

---

## 5. Performance

Maestro is built to take load off the database, the scaling bottleneck of
the legacy path, and to fill capacity the instant it exists.

**It fills the farm immediately.** Because Maestro places across the whole
farm in a single tick, rather than booking one host at a time as each host
reports, it saturates idle capacity in one pass instead of waiting for a report
from every host. From a cold start in the DB-backed simulator it drove 1553
hosts (~57k cores) from idle to ~100% utilization in about 40 seconds, booking
on the order of hundreds of frames per second, and holds a steady backlog at
full utilization thereafter. The legacy report-driven path can only book a host
when that host next reports, so a cold farm fills at the report rate.

**One batched commit instead of a transaction per frame.** The legacy path
books each frame in its own `@Transactional` call, so booking N frames is N
transactions, every one taking row locks on the same few hot accounting rows
(subscription, folder_resource, point, layer_stat, job_stat). Under load those
transactions serialize on the shared rows and per-transaction BEGIN/COMMIT
overhead dominates. Maestro lands every booking for a tick in a single
transaction (`startFramesAndProcsBatch`, section 3.3): a batched frame UPDATE (a
VALUES join keyed on `(pk_frame, int_version)`), a multi-row proc INSERT, one
summed `UPDATE host` per host, and the resource-counter deltas accumulated in
memory and flushed as one UPDATE per hot row instead of one per proc. Thousands
of contended per-proc writes collapse into a few dozen, and a deadlock-free lock
order (layer_stat then job_stat, both sorted; `lockStatRowsForBatch`) keeps the
batch from ever deadlocking against a concurrent frame completion. The effect is
a dramatic drop in row-lock contention on exactly the rows every booking and
every completion must touch.

**Query count scales with host-spec groups, not hosts.** The legacy dispatcher
is reactive and per-host: every host report runs `findDispatchJobs(host)`, a
heavy multi-table join, so the count of heavy candidate queries grows with the
host count and the report rate, a per-host "query storm" that worsens as the
farm grows. Maestro is proactive and farm-wide: one host-snapshot query per
tick, one candidate read per tick, and the hosts bucketed into static spec
groups that each cut their candidates from that read in memory. That is O(1)
heavy queries per tick instead of O(H) per report cycle (H = hosts), and
instead of O(G) (G = distinct host specs) as an earlier Maestro did: on a
production farm G reached ~80 and the per-group query, with its per-row tag
regex over every pending layer, was 150 ms, so the candidate phase alone was
~12 s per tick. The plan
reads are one indexed `LIMIT` query per planned layer per tick, however many
hosts the layer lands on; the per-host work left is in-memory proc building.
Placement scoring is O(candidates x hosts), but that is in-memory arithmetic
over the snapshot, not database work.

**The completion queue is a gauge, read at scrape time.**
`cue_maestro_completion_queue_depth` is the number of frame completions this
Cuebot has acknowledged and holds for the tick's drain, and
`cue_maestro_completion_queue_oldest_age_seconds` is how long the head of that
queue has waited, which is the floor on every completion behind it. Both read
the queue when Prometheus scrapes rather than once per tick, because the queue
grows exactly when the tick stalls. The age is the number to alert on: past
`maintenance.orphaned_proc_age_seconds` the orphan sweep treats a queued
completion's proc as dead and resets its finished frame to WAITING.

**Every tick is split by phase in Prometheus.** Beside the tick histogram
`cue_maestro_tick_duration_seconds`, `cue_maestro_tick_phase_seconds{phase}`
times each phase of the leader's tick: `drain` (queued completions applied),
`snapshot` (hosts and procs read), `place` (the candidate read, the pins and
scoring), `read` (plan reads and the folder/limit trims), `commit` (the chunked
bookings) and `usage` (the live show-usage and farm-health reads). `place` is
also split into `candidates` (its SQL, the tick's one candidate read),
`auto_memory` (the auto memory sizing over that read: the rss percentile reads
of section 3.9 and the booked-memory publish), `pins` (the in-memory pin
resolution over that read) and `score` (the rest: the group
cuts, in-memory placement, the per-candidate epilogue, the waitlist tally and
the reservation grants), which add up to `place`. A growing
tail names the phase that grew; the sandbox Maestro dashboard plots the p95 of
each. The same split is logged at INFO (`Maestro tick breakdown`) for any tick
over one second, and again at WARN (`Maestro slow tick`) for any tick over
ten seconds, so a deployment logging at WARN still sees the breakdown of the
ticks that matter.

**Roughly 10x less DB traffic overall.** Together these move the design from "a
transaction per booking decision plus a heavy join per host report" to
"in-memory planning with one batched commit per tick." In the DB-backed
simulator that is about an order of magnitude less database traffic in steady
state, and more than that on the worst-case per-frame row-fetch: the legacy path
fetched on the order of ~75,000 rows per completed frame, Maestro ~1,000.
The database is still the remaining ceiling, not Maestro, but Maestro
already takes most of the load off it.

---

## 6. Configuration

| Property | Default | Meaning |
|---|---|---|
| `maestro.enabled` | `no` | Rollout switch: `no` (off, legacy owns every show), `facility` (Maestro owns all shows, legacy BookingQueue globally suppressed except for local host assignments, §3.10), or `managed` (Maestro owns only shows flagged `b_scheduler_managed=true`, set per show via the show API; legacy keeps the rest). Back-compat: `true`=facility, `false`=no. |
| `maestro.read_pool_size` | = launch pool size | Threads for the parallel per-host plan reads (read-only, DB-bound). |
| `maestro.launch_pool_size` | `8` | Threads for the RQD launches of each committed chunk. The queue in front of them is unbounded. |
| `maestro.layer_candidates_per_group_max` | `2000` | Cap on candidate layers a group draws from the tick's candidate read. |
| `maestro.reservations_enabled` | `true` | Enable reservations and backfill. When off, pure placement scoring. |
| `maestro.reservation_block_seconds` | `300` | Net blocked time a layer must accrue before it may reserve. |
| `maestro.reservation_max_fraction` | `0.5` | Max fraction of a layer's fitting hosts that reservations may hold. |
| `maestro.reservation_max_grantees` | `8` | Max distinct layers holding reservations farm-wide. |
| `maestro.reservation_width_ratio` | `4` | Width gate (§3.2): a blocked layer may reserve only if its frame width (cores or memory, in core-equivalents) is at least this many times its smallest competitor's, the waiting stream in its group or the frames running on the hosts it fits. Higher is stricter; values below 1 are clamped to 1. |
| `maestro.backfill_enabled` | `true` | Allow lower-priority frames to backfill draining reserved hosts. |
| `maestro.locality_enabled` | `true` | Prefer hosts already running the layer (co-locality / cache coherence). |
| `maestro.locality_bonus` | `8.0` | Score bonus for a co-located host. Applied after fit/reservation filtering, so it never overrides them. |
| `maestro.locality_window_frames` | `64` | Cache-warmth window (§3.7): a vacated host keeps a decayed pull on its layer until this many foreign frames have displaced its cache. 0 disables. |
| `maestro.stat_interval_seconds` | `300` | Cadence of the consolidated INFO `Maestro stat:` line (Maestro health, farm fill, throughput, reservations). Lower it for live debugging. |
| `maestro.host_limit_seat_bonus` | `16.0` | Score bonus per HOST-type limit the host already holds a seat in; packs limited work onto the fewest machines. |
| `maestro.layer_host_max_frac` | `0.25` | SOFT per-host layer cap: one layer may hold at most this fraction of a host's cores (as frames, never below `maestro.layer_host_cap_min_frames`), so a flood spills across hosts instead of blanketing one. The cap yields when it is the only blocker: a fitting idle host that only the cap refuses is given to the layer (rss-proven layers only), so a lone farm-sized layer fills the farm instead of stranding it. On a busy farm no such host exists and the cap holds. 0 disables. |
| `maestro.mem_per_core` | `0` | Memory-per-core ratio (KB) for rss-driven layer sizing (§3.9). 0 (the default) derives it from each group's own hosts; set e.g. 4194304 to pin 4G/core studio-wide. |
| `maestro.plan_zero_warn_ticks` | `40` | Consecutive ticks a layer may plan but commit zero frames before a WARN names it (a commit-time gate Maestro does not model is rejecting it). |
| `maestro.commit_split_max_tx` | `64` | Retry transactions one tick may spend containing failed commit chunks (`commitContained`). A split costs two; a bad booking in a chunk of H hosts costs about 2·log₂(H). When spent, a failing piece is dropped whole (the old whole-chunk behaviour), which bounds a tick in which everything fails. Healthy ticks spend nothing. |
| `maestro.commit_chunk_frames` | `500` | Most frames one commit transaction books (`commitInChunks`); chunks are cut on host boundaries, so a host's bookings never span two transactions. |
| `maestro.layer_host_cap_min_frames` | `8` | Floor, in frames, of the per-host layer cap (`maestro.layer_host_max_frac`), so small hosts still anchor a cache-warm batch. |
| `maestro.probe_frames` | `8` | Frames an unproven layer (sized to 1 core, no rss reported yet) may run before its rss is known, and the successes a layer needs before auto memory sizes it from them (§3.9). |
| `maestro.auto_mem_percentile` | `0.9` | Percentile of succeeded-frame rss an auto-memory layer is sized to (§3.9). |
| `maestro.auto_mem_headroom` | `0.10` | Fraction added on top of that percentile (§3.9). |
| `maestro.auto_mem_refresh_seconds` | `60` | Minimum age of a layer's cached percentile before it is re-read, and only after more of its frames succeeded (§3.9). |
| `maestro.auto_mem_refresh_max_layers` | `500` | Most layers whose percentile one tick re-reads; no figure first, then the stalest (§3.9). |
| `maestro.priority_exponent` | `1.5` | Exponent on job priority in the placement and candidate lotteries (weight = priority^exponent, §3.5). 1.0 is proportional to priority. |
| `maestro.drain_chunk_completions` | `20` | Frame completions applied per drain transaction at the start of each tick. Small, so no booking waits long on a host row the drain holds. |
| `maestro.leader_probe_strikes` | `2` | Consecutive failed liveness probes of the lock connection before the leader gives up the lock; a closed connection demotes at once (§7). |
| `maestro.slow_tick_warn_ms` | `10000` | A tick slower than this is logged at WARN with its phase breakdown. |
| `maestro.group_count_warn_threshold` | `100` | Host-spec group count at which a (5-minute throttled) WARN flags hosts fragmenting into near-per-host groups. |
| `maestro.shutdown_tick_wait_seconds` | `30` | How long shutdown waits for a tick in flight, so its committed chunks reach the launch pool. |
| `maestro.shutdown_launch_drain_seconds` | `30` | How long shutdown then waits for queued launches; a launch that misses it is left to the orphaned-proc sweep. |
| `maestro.forward_completions_to` | *(empty)* | Completion-forward relay (rollout scaffolding, read only when `maestro.enabled=no`): comma-separated `host:port` report endpoints of the isolated Maestro deployment (leader and standby). When set, a legacy cuebot forwards a scheduler-managed show's `FrameCompleteReport`s there unmodified over the report gRPC (a local-dispatch proc's report is never forwarded, §3.10); any failure processes the report locally through the legacy path. Empty disables the relay (see §6.2). |
| `maestro.forward_deadline_ms` | `1500` | gRPC deadline for one forward attempt; exactly one attempt per report, then the local fallback. |
| `maestro.forward_breaker_failures` | `3` | Consecutive forward failures that open the breaker. |
| `maestro.forward_breaker_cooldown_s` | `30` | While open, managed-show reports take the instant local fallback with no gRPC call; after the cooldown the next report is the probe. |
| `dispatcher.job_frame_dispatch_max` | `8` | The legacy per-call cap on a job's bookings. Not applied by Maestro: `planHost` reads nothing and plans exactly the slice it is handed, sized by the planner. |
| `dispatcher.host_frame_dispatch_max` | `12` | The legacy per-call cap on a host's bookings. Not applied by Maestro: a host's bookings per tick are the slices the planner accounted for it, each delivered whole. |

**Rollback** is a single flag: set `maestro.enabled=no` and the legacy
dispatcher resumes on the next Cuebot restart (the property is read from
configuration at startup; nothing refreshes it in place). Progressive rollout
works the same way in reverse, and needs no restart at all: in `managed` mode,
clearing a show's `b_scheduler_managed` flag hands it straight back to the
legacy dispatcher.

---

### 6.1 Several cuebots in managed mode

Run every cuebot in the same mode during a migration. The report of a
managed show's frame lands on whichever cuebot its host reports to. Memory is
safe on any of them: every cuebot, whatever its mode, leaves a managed show's
layer memory alone and records an OOM as the frame's retry floor in the
database, which the leader reads. That holds only once every cuebot runs this
version: one still on the previous release keeps ratcheting managed layers'
memory from host reports and keeps its OOM bumps in its own memory. Upgrade
every cuebot together, and apply migration V52 before the first new cuebot
starts. One ledger is exact only when one cuebot
files every managed report: the per-show cores and running frames gauges (this
leader's bookings minus the drains it saw). With several managed-mode cuebots
the gauges drift above the truth until a show drains to zero. They need a
shared home (a read the tick already makes for the affinity map); that is
tracked for the next series.

### 6.2 Completion forwarding to an isolated deployment

When the managed pair runs isolated (its own hosts, an address no RQD knows),
the completion pipeline would stay dormant until the facility flip. Setting
`maestro.forward_completions_to` on the legacy cuebots closes that gap: a
managed show's `FrameCompleteReport` is relayed, unmodified, into the pair's
own report servant (except a local-dispatch proc's, which this cuebot files
through the legacy path so the proc's next local frame is booked, §3.10), so
the drain path validated in production is byte-for-byte
the facility-mode path and the leader cannot tell a forwarded report from a
direct one (including the transport: the same plaintext, unauthenticated
report gRPC the RQDs use, so the relay must stay on the trusted internal
network -- it adds no new trust boundary and must not be given one to cross).
It also answers §6.1's split-ledger concern for that topology:
with forwarding healthy, one cuebot files every managed report. One attempt
per report with a short deadline; every failure falls back to the local legacy
path (never a retry signal to RQD -- RQD already delivered its report), and a
consecutive-failure breaker keeps a down leader from taxing the report
threads. A timed-out-but-delivered forward double-processes; the
version-guarded stop and the run-ownership fences resolve it exactly like a
duplicate report, visible in the stale/superseded counters. Outcomes are
counted in `cue_completion_forward_total{outcome}` (`forwarded`,
`fallback_error`, `fallback_breaker`) on the forwarding cuebots. Two limits
to know: the ACK mirrors the RQD contract -- it means the pair resolved and
QUEUED the completion, not that it was durably filed, so a receiver crash
before its next tick loses the queued completion until host-report
reconciliation reclaims the frame (facility mode's documented crash
contract); and the breaker trips only on failed attempts, so a slow-but-ACKing
receiver is not a breaker condition -- each managed report waits at most one
`forward_deadline_ms` on a report thread, which is the accepted tax. The hook is
gated on `maestro.enabled=no`, so a Maestro cuebot can never forward to
itself; when the facility flips and no legacy cuebot remains, the relay is
inert and gets deleted. The FORWARD simulator scenario (nightly) covers the
steady path, the breaker fallback across an outage, and the ambiguity races.

## 7. Failure modes

- **Commit collision** (`frame.int_version` / resource guard): the frame is
  dropped from the batch, stays WAITING, picked up next tick. Logged at debug.
- **Leader loss** (session drop): the advisory lock releases automatically;
  another Cuebot becomes leader on its next tick. Placement resumes at once,
  but reservations re-arm only as blocked layers re-accrue
  `reservation_block_seconds` (the block-time bucket is in-memory).
- **Slow commit**: a chunk's transaction is synchronous on the planning
  thread, so a slow database delays the next tick directly (no worker pool
  hides it). The chunk bounds the lock window and the wait. This is the one
  place where DB latency gates the tick rate.
- **Failed chunk**: the chunk rolls back alone, then is split at the host
  boundary nearest its middle and each half committed in its own transaction,
  recursively (`commitContained`), until the failure is down to one host's
  bookings, which are dropped: their frames stay WAITING for the next tick and
  one WARN names the host, the jobs and the root cause (the SQL error behind
  the wrappers). Every other booking of the chunk lands in the same tick. The
  retry is safe because a failed transaction rolled back whole and the retry
  goes through the same frame-version guard. Splitting is bounded by
  `maestro.commit_split_max_tx` per tick and stops when the leader lost the
  lock; a piece that cannot be retried is dropped whole. Exposed as
  `cue_maestro_commit_retry_tx_total` and
  `cue_maestro_commit_dropped_bookings_total`, and on the slow-tick line as
  `splits=N dropped=M`. The tick goes on.
- **Failed launch**: a launch whose RPC failed without proof that the frame
  never started is resolved before anything is released (`launchOne`): the
  frame may be running on the host, so two not-running polls are required,
  and the booking is kept otherwise (with `dispatcher.launch_confirm_budget_ms`
  at zero the legacy release-first rollback applies instead). The polls run
  on the dispatcher's launch confirmation pool
  (`dispatcher.launch_confirm_pool_size`), not on the launch thread, which
  moves on to the next booking while this one stays booked until resolved.
  A definite failure unbooks the proc, clears the frame on the version the
  batch start kept in step, and kills on the host only when the clear
  matched: a clear that matched no row means the frame moved on, and a kill
  addressed by host and frame would hit the new run. A launch that waited
  more than half the orphan age in the pool's queue
  (`maintenance.orphaned_proc_age_seconds`, 600 s by default, so 300 s) is
  rolled back unsent and
  without a kill: at the orphan age the maintenance pass releases the proc
  and the next tick rebooks the frame. A host whose launch breaker is open
  (`grpc.rqd_launch_breaker_failures` consecutive launches with unknown
  outcome, skipped for `grpc.rqd_launch_breaker_cooldown_s`) is left out of
  the plan reads, and a booking whose host's breaker opened after the plan
  is rolled back unsent the same way.
- **Leader loss mid-commit**: the chunk loop checks the lock connection before
  each chunk and demotes when it is gone; the frames left stay WAITING for the
  next leader, which plans from the database. The lost leader's reservations,
  blocked debt, warmth and odometers go with the lock, on the tick thread.
  The probe is one `isValid(1)` per chunk. A closed connection demotes at
  once; a probe that times out is ambiguous, so only
  `maestro.leader_probe_strikes` (default 2) consecutive misses demote, even
  if the leader in fact still held the lock. That is the chosen side:
  one takeover and a rebuilt planner memory cost less than a chunk committed
  without the lock.
- **Failed chunk, second order**: a flush that fails leaves nothing for the
  next piece; the deltas of a rolled-back attempt are discarded with it, so a
  retry credits only its own procs.
- **Slow RQD launch**: absorbed by the launch pool. Its queue is unbounded, so
  a committed booking is always launched and a slow RQD shows as launch
  latency, never as lost work. A launch is refused only while the pool shuts
  down; a planned shutdown (`onShutdown`) marks itself, releases the leader
  lock, so a standby takes over at once, waits for a tick in flight, then
  drains the pool for up to thirty seconds. A tick that raced the shutdown
  takes no leadership and commits no further chunk.
- **Empty snapshot** (no UP/OPEN hosts): tick is a no-op; reservations are
  left intact.
- **Spec-group explosion**: if the host-spec group count approaches the host
  count (commonly a host name leaking into the tag set), planning degrades to
  one candidate cut and one placement pass per host. The candidate read is
  one query per tick whatever the count, but the in-memory work scales with it.
  Maestro logs a throttled WARNING (at most once every few minutes) so it is
  caught without flooding the log.
- **A pin that names no host**: cuebot auto-adds each host's own name as a
  tag and `normalizeTags` strips it from the group key (that is what prevents
  the group explosion above); a layer tagged with host names is placed through
  the in-memory pin resolution instead (§3.10). A name that resolves to no UP and OPEN host
  in the job's facility waits with the reason `no host`, so a stale machine
  list shows on the waitlist panel instead of sitting `WAITING` in silence.

**Observability.** Per-tick detail is DEBUG; INFO carries one consolidated
`Maestro stat:` line per `maestro.stat_interval_seconds` (default 5 minutes):

```
Maestro stat: win=300s ticks=920 skipped=0 lockLost=12 avgTick=556ms maxTick=1840ms
  | farm hosts=1553 idleHosts=9 cores=57088 idleCores=74 util=99.9% groups=5
  | flow committed=98210 planned=104900 raceLost=6690 drained=98180 postQ=0
  | resv held=52 reservedCores=418 granted=31 reqs=11 backfilled=88 backfilledCores=176
```

It groups Maestro health and HA leadership (ticks won, `skipped` = fired while
the previous tick still ran, `lockLost` = another Cuebot held the lock, avg/max
tick), farm fill (hosts, idle hosts, cores, idle cores, utilization, host-spec
group count), throughput and loss (committed procs, frames planned, `raceLost` =
frames lost to the version race, RQD launches dropped, frame-completions
`drained`, the post-complete queue's depth at the stat), and
reservation/backfill activity (reservations held and the cores
they hold, newly granted, requested, frames backfilled and the cores they
reclaimed). When any license pool is active a fifth `lic` segment follows (seats
booked, held, trimmed). Every Cuebot emits it,
leader or standby, so a standby that never wins the lock still heartbeats
(`ticks=0`, `lockLost` high), distinguishing a standby from a dead process. The
line is meant to be pasted straight into a bug report.

---

## 8. Simulator (maestro-sim)

Maestro ships with a full DB-backed simulator under `sandbox/maestro-sim/`. It
is not a model of Cuebot, it *is* Cuebot: a real Cuebot process and a real
Postgres, driven over gRPC by a fake render farm, so every booking goes through
the exact production path (the real Maestro scheduler, the real SQL, the real
frame-complete handler). That makes it the integration test unit tests cannot
be, and the place to measure behaviour that only shows up under load.

One command brings the whole stack up from nothing:

    sandbox/maestro-sim/simulate.py --mode new --feed 240 --metrics 220

It initdb's a Postgres cluster, applies the cuebot schema (Flyway migrations,
tracked so a cluster that survives across runs still picks up new ones), seeds
it, builds cuebot, registers the farm, starts a fake RQD plus a continuous
status reporter, feeds a workload, prints live metrics, and tears the run down
on the next invocation. Runs are reproducible (seeded RNG) and need no manual
setup on a fresh box.

What it reproduces faithfully:

  - **A real farm's shape.** 1553 hosts and ~57k cores across three real host
    classes (jaime 128c, ram 32c, elk 16c), with realistic usable-memory cuts
    for the OS, RQD and cache, so memory binds, not just cores.
  - **A production-shaped workload.** Per-layer core counts, memory and frame
    durations are sampled from real-farm CSV distributions, with heavy-tailed
    (lognormal) per-layer memory.
  - **A concurrent driver.** Frame completions and host status are reported in
    parallel, the way thousands of independent RQDs do, so a slow serial
    reporter cannot accidentally flatter a worse scheduler.

What it can simulate (the knobs):

  - `--mode new|old`: A/B Maestro against the legacy dispatcher on an
    identical workload.
  - `--feed` / `--jobs`: a sustained saturated backlog or a fixed job set, for
    steady-state utilization and drain time.
  - `--compress`: scale frame durations to find the utilization plateau and the
    cuebot/DB frame-lifecycle ceiling.
  - `--strand`: the starvation test, inject wide 64-core jobs (mixed equal/high
    priority) and watch them strand or get rescued by reservations and backfill.
  - `--reservations`, `--reservation-block-seconds`, `--reservation-max-fraction`,
    `--reservation-max-grantees`, `--no-backfill`: exercise the full EASY/Maui
    reservation and backfill machinery.
  - `--mem-heavy`: the low-utilization test, flood the farm with small,
    single-threaded, memory-hungry jobs so RAM binds and cores strand; the GB
    value dials the plateau (around 16 GB gives ~27% core utilization, 32 GB
    ~17%, while memory pins near 100%).
  - `--tags`: the production capability-routing model (size classes tied to host
    types).
  - `--gpu F`: a fraction of layers become GPU layers (few cores + 1 GPU + GPU
    memory), runnable only on GPU hosts.
  - `--mem-failure-rate`: inject OOM failures so cuebot bumps layer memory and
    requeues, exercising the retry path.
  - `--license-test`: live application licenses against a fake license server
    that counts the farm's own usage plus artist holds (scenarios LICENSE and
    LICENSE_NO_HOSTS in `--verify`; `--with-licenses` rides the licensed load
    along FAILOVER, where the standby polls via the `script:` provider).
  - `--hosts`: shrink the farm to a few machines for legible, watchable debugging.

What it measures, live (`live_stats`): real core utilization (cores actually
backing a frame), running/waiting/orphaned-proc counts, frames completing and
booking per second, Postgres commits per second, cache-hit ratio and connection
states, per-priority big-job stranding, and a DB-load view (transactions and
rows fetched per completed frame, busiest tables). That is how the numbers in
section 5 was produced.

See `sandbox/maestro-sim/README.md`
for what the simulator does, the `--verify` self-test, and the full flag reference.

## 9. Testing

An offline simulator that A/B tests the legacy dispatcher and Maestro
against a production-shaped workload lives on the `sim` branch under
`benchmarks/sim_cpp/`. It models the workload service
mix, the operator core/tag pre-pass, KSM co-location, and simulated DB time.
Use it for algorithmic experiments; use a real small-facility trial for
production validation.
