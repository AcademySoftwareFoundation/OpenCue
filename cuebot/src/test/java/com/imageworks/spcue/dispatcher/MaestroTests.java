/*
 * Copyright Contributors to the OpenCue Project
 *
 * Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except
 * in compliance with the License. You may obtain a copy of the License at
 *
 * http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software distributed under the License
 * is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express
 * or implied. See the License for the specific language governing permissions and limitations under
 * the License.
 */

package com.imageworks.spcue.dispatcher;

import java.lang.reflect.Field;
import java.sql.Connection;
import java.sql.PreparedStatement;
import java.lang.reflect.Method;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collection;
import java.util.Collections;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.atomic.AtomicBoolean;

import org.junit.Test;
import org.mockito.ArgumentCaptor;
import org.mockito.InOrder;
import org.springframework.mock.env.MockEnvironment;
import org.springframework.transaction.PlatformTransactionManager;

import com.imageworks.spcue.DispatchFrame;
import com.imageworks.spcue.DispatchHost;
import com.imageworks.spcue.DispatchJob;
import com.imageworks.spcue.FrameDetail;
import com.imageworks.spcue.LayerDetail;
import com.imageworks.spcue.VirtualProc;
import com.imageworks.spcue.dao.MaestroDao;
import com.imageworks.spcue.dao.ProcDao;
import com.imageworks.spcue.dao.postgres.MaestroDaoJdbc;
import com.imageworks.spcue.grpc.job.FrameState;
import com.imageworks.spcue.grpc.report.FrameCompleteReport;
import com.imageworks.spcue.service.HostManager;
import com.imageworks.spcue.rqd.RqdClient;
import com.imageworks.spcue.rqd.RqdLaunchUnknownOutcomeException;
import com.imageworks.spcue.util.CueUtil;

import static org.junit.Assert.assertArrayEquals;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertSame;
import static org.junit.Assert.assertTrue;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.ArgumentMatchers.anyDouble;
import static org.mockito.ArgumentMatchers.anyInt;
import static org.mockito.ArgumentMatchers.anyList;
import static org.mockito.ArgumentMatchers.anyLong;
import static org.mockito.ArgumentMatchers.anyString;
import static org.mockito.ArgumentMatchers.argThat;
import static org.mockito.ArgumentMatchers.eq;
import static org.mockito.Mockito.doThrow;
import static org.mockito.Mockito.inOrder;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.never;
import static org.mockito.Mockito.times;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.when;

/**
 * Unit tests for the pure, side-effect-free logic in {@link Maestro}: tag normalization, host
 * grouping, the fit check, the per-tick frame prediction, and the E-PVM placement score. These need
 * no Spring context or database; the test lives in the dispatcher package so it can reach the
 * package-private static helpers and POJOs.
 */
public class MaestroTests {

    /** Core points per whole core (host int_cores_idle is in core points). */
    private static final int CORE = 100;
    /** One gigabyte expressed in kilobytes (host/layer mem values are in KB). */
    private static final long GB = 1024L * 1024L;

    private static Maestro.BookableHost host(String alloc, String tags, String os, int coresIdle,
            long memIdle, int gpusIdle, long gpuMemIdle, int coresTotal, long memTotal,
            int gpusTotal, long gpuMemTotal) {
        Maestro.BookableHost h = new Maestro.BookableHost();
        h.hostId = "host";
        h.hostName = "host";
        h.pkAlloc = alloc;
        h.pkFacility = "facility0";
        h.tagsRaw = tags;
        h.os = os;
        h.coresIdle = coresIdle;
        h.memIdle = memIdle;
        h.gpusIdle = gpusIdle;
        h.gpuMemIdle = gpuMemIdle;
        h.coresTotal = coresTotal;
        h.memTotal = memTotal;
        h.gpusTotal = gpusTotal;
        h.gpuMemTotal = gpuMemTotal;
        h.runningProcs = 0;
        return h;
    }

    /** Host whose idle resources equal its totals (fully free). */
    private static Maestro.BookableHost freeHost(int cores, long mem, int gpus, long gpuMem) {
        return host("alloc", "tags", "Linux", cores, mem, gpus, gpuMem, cores, mem, gpus, gpuMem);
    }

    private static Maestro.LayerCandidate layer(int coresMin, long memMin, int gpusMin,
            long gpuMemMin) {
        Maestro.LayerCandidate c = new Maestro.LayerCandidate();
        c.layerId = "layer";
        c.jobId = "job";
        c.showId = "show";
        c.layerCoresMin = coresMin;
        c.layerMemMin = memMin;
        c.layerGpusMin = gpusMin;
        c.layerGpuMemMin = gpuMemMin;
        c.priority = 100;
        c.jobCoresInUse = 0;
        c.jobMaxCores = Integer.MAX_VALUE;
        c.showCoresInUse = 0;
        c.showBurstCores = Integer.MAX_VALUE;
        c.waitingFrameCount = 100;
        return c;
    }

    // ---- normalizeTags ----------------------------------------------------

    @Test
    public void normalizeTagsHandlesNullAndBlank() {
        assertEquals("", Maestro.normalizeTags(null));
        assertEquals("", Maestro.normalizeTags(""));
        assertEquals("", Maestro.normalizeTags("   "));
    }

    @Test
    public void normalizeTagsSortsAndCollapsesWhitespace() {
        assertEquals("desktop linux", Maestro.normalizeTags("linux desktop"));
        assertEquals("a b c", Maestro.normalizeTags("c   a b"));
    }

    @Test
    public void normalizeTagsIsOrderIndependent() {
        assertEquals(Maestro.normalizeTags("linux desktop"),
                Maestro.normalizeTags("desktop linux"));
    }

    @Test
    public void normalizeTagsDedupsAndStripsHostName() {
        // cuebot stores "general general <hostname>"; grouping must reduce
        // that to just "general" so same-spec hosts group together.
        assertEquals("general", Maestro.normalizeTags("general general elk0001", "elk0001"));
        // host-name exclusion is case-insensitive.
        assertEquals("general", Maestro.normalizeTags("general ELK0001", "elk0001"));
    }

    @Test
    public void groupByHostSpecCollapsesHostsThatDifferOnlyByNameTag() {
        // Two hosts, identical spec, each carrying its own name as a tag.
        Maestro.BookableHost a =
                host("alloc", "general a-host", "Linux", 100, GB, 0, 0, 100, GB, 0, 0);
        a.hostName = "a-host";
        Maestro.BookableHost b =
                host("alloc", "general b-host", "Linux", 100, GB, 0, 0, 100, GB, 0, 0);
        b.hostName = "b-host";

        Map<Maestro.HostSpecKey, List<Maestro.BookableHost>> groups =
                Maestro.groupByHostSpec(Arrays.asList(a, b));

        assertEquals(1, groups.size());
        assertEquals(2, groups.values().iterator().next().size());
    }

    // ---- groupByHostSpec --------------------------------------------------

    @Test
    public void groupByHostSpecUsesGpuTotalsNotIdle() {
        // A fully-booked GPU host (gpusIdle == 0) must still group as a GPU
        // host: GPU presence is static hardware, keyed off totals. This is
        // the regression guard for the idle-vs-total grouping fix.
        Maestro.BookableHost gpuFullyBooked =
                host("a", "t", "Linux", 100, GB, 0, 0, 200, 2 * GB, 2, 8 * GB);
        Maestro.BookableHost cpuOnly = host("a", "t", "Linux", 100, GB, 0, 0, 200, 2 * GB, 0, 0);

        Map<Maestro.HostSpecKey, List<Maestro.BookableHost>> groups =
                Maestro.groupByHostSpec(Arrays.asList(gpuFullyBooked, cpuOnly));

        assertEquals(2, groups.size());

        boolean gpuKeyHasGpu = false;
        boolean cpuKeyHasGpu = true;
        for (Map.Entry<Maestro.HostSpecKey, List<Maestro.BookableHost>> e : groups.entrySet()) {
            if (e.getValue().contains(gpuFullyBooked)) {
                gpuKeyHasGpu = e.getKey().hasGpu;
            }
            if (e.getValue().contains(cpuOnly)) {
                cpuKeyHasGpu = e.getKey().hasGpu;
            }
        }
        assertTrue("fully-booked GPU host must group as GPU host", gpuKeyHasGpu);
        assertFalse("CPU-only host must not group as GPU host", cpuKeyHasGpu);
    }

    @Test
    public void groupByHostSpecMergesEquivalentTagOrderings() {
        Maestro.BookableHost a = host("a", "linux desktop", "Linux", 100, GB, 0, 0, 100, GB, 0, 0);
        Maestro.BookableHost b = host("a", "desktop linux", "Linux", 100, GB, 0, 0, 100, GB, 0, 0);

        Map<Maestro.HostSpecKey, List<Maestro.BookableHost>> groups =
                Maestro.groupByHostSpec(Arrays.asList(a, b));

        assertEquals(1, groups.size());
        assertEquals(2, groups.values().iterator().next().size());
    }

    @Test
    public void groupByHostSpecSeparatesFacility() {
        // The candidate query binds the group's facility (jobs run only in
        // their own facility, like the legacy job.pk_facility clause), so the
        // key must honor it even though in practice facility follows alloc.
        Maestro.BookableHost facA = host("a1", "t", "Linux", 100, GB, 0, 0, 100, GB, 0, 0);
        Maestro.BookableHost facB = host("a1", "t", "Linux", 100, GB, 0, 0, 100, GB, 0, 0);
        facB.pkFacility = "facility1";

        Map<Maestro.HostSpecKey, List<Maestro.BookableHost>> groups =
                Maestro.groupByHostSpec(Arrays.asList(facA, facB));

        assertEquals(2, groups.size());
    }

    @Test
    public void groupByHostSpecSeparatesAllocAndOs() {
        Maestro.BookableHost alloc1 = host("a1", "t", "Linux", 100, GB, 0, 0, 100, GB, 0, 0);
        Maestro.BookableHost alloc2 = host("a2", "t", "Linux", 100, GB, 0, 0, 100, GB, 0, 0);
        Maestro.BookableHost otherOs = host("a1", "t", "Windows", 100, GB, 0, 0, 100, GB, 0, 0);

        Map<Maestro.HostSpecKey, List<Maestro.BookableHost>> groups =
                Maestro.groupByHostSpec(Arrays.asList(alloc1, alloc2, otherOs));

        assertEquals(3, groups.size());
    }

    // ---- fitsOnHost -------------------------------------------------------

    @Test
    public void fitsOnHostAcceptsExactFit() {
        assertTrue(Maestro.fitsOnHost(layer(CORE, GB, 0, 0), freeHost(CORE, GB, 0, 0)));
        assertTrue(Maestro.fitsOnHost(layer(CORE, GB, 1, GB), freeHost(CORE, GB, 1, GB)));
    }

    @Test
    public void fitsOnHostRejectsWhenAnyDimensionShort() {
        Maestro.LayerCandidate cpu = layer(CORE, GB, 0, 0);
        assertFalse(Maestro.fitsOnHost(cpu, freeHost(CORE - 1, GB, 0, 0)));
        assertFalse(Maestro.fitsOnHost(cpu, freeHost(CORE, GB - 1, 0, 0)));

        Maestro.LayerCandidate gpu = layer(CORE, GB, 1, GB);
        assertFalse(Maestro.fitsOnHost(gpu, freeHost(CORE, GB, 0, GB)));
        assertFalse(Maestro.fitsOnHost(gpu, freeHost(CORE, GB, 1, GB - 1)));
    }

    // ---- classifyFragmentation --------------------------------------------

    @Test
    public void classifyFragmentationSplitsByFirstFailingGate() {
        // cores: an 8-core layer, but no host has more than 4 idle cores.
        List<Maestro.BookableHost> small = Arrays.asList(freeHost(4 * CORE, 100 * GB, 0, 0),
                freeHost(4 * CORE, 100 * GB, 0, 0));
        assertEquals("cores", Maestro.classifyFragmentation(layer(8 * CORE, GB, 0, 0), small));

        // memory: cores fit, but no host has the RAM the layer needs.
        List<Maestro.BookableHost> lowMem = Arrays.asList(freeHost(8 * CORE, 2 * GB, 0, 0));
        assertEquals("memory", Maestro.classifyFragmentation(layer(CORE, 8 * GB, 0, 0), lowMem));

        // gpu: cores and RAM fit, but the layer needs a GPU no host has.
        List<Maestro.BookableHost> noGpu = Arrays.asList(freeHost(8 * CORE, 100 * GB, 0, 0));
        assertEquals("gpu", Maestro.classifyFragmentation(layer(CORE, GB, 1, GB), noGpu));

        // fit: a host fits the layer fully, so it was gated (reservation or license
        // seat); the caller resolves that into held/license.
        List<Maestro.BookableHost> roomy = Arrays.asList(freeHost(8 * CORE, 100 * GB, 2, 4 * GB));
        assertEquals("fit", Maestro.classifyFragmentation(layer(CORE, GB, 1, GB), roomy));
    }

    // ---- strandedWholeCores -----------------------------------------------

    @Test
    public void strandedCountsIdleCoresNoWaiterCanBuy() {
        // Memory-stranded host: 8 cores idle but 1G left, so the waiting
        // 1-core/4G layer cannot buy them. The balanced host next to it sells.
        Maestro.BookableHost stranded = loadedHost(32 * CORE, 128 * GB, 8 * CORE, 1 * GB);
        Maestro.BookableHost roomy = loadedHost(32 * CORE, 128 * GB, 8 * CORE, 64 * GB);
        assertEquals(8, Maestro.strandedWholeCores(Arrays.asList(stranded, roomy),
                Arrays.asList(layer(CORE, 4 * GB, 0, 0))));
    }

    @Test
    public void strandedIsZeroWithoutDemand() {
        // Idle without anything waiting is just idle, and a candidate whose
        // backlog drained this tick no longer counts as demand.
        Maestro.BookableHost hungry = loadedHost(32 * CORE, 128 * GB, 8 * CORE, 1 * GB);
        assertEquals(0, Maestro.strandedWholeCores(Arrays.asList(hungry), new ArrayList<>()));
        Maestro.LayerCandidate drained = layer(CORE, 4 * GB, 0, 0);
        drained.waitingFrameCount = 0;
        assertEquals(0, Maestro.strandedWholeCores(Arrays.asList(hungry), Arrays.asList(drained)));
    }

    @Test
    public void strandedSkipsSubMinimumSlivers() {
        // Below CORE_POINTS_RESERVED_MIN nothing can ever be reserved; such
        // crumbs are a full host's round-off, not stranding.
        Maestro.BookableHost sliver = loadedHost(32 * CORE, 128 * GB, 5, 1 * GB);
        assertEquals(0, Maestro.strandedWholeCores(Arrays.asList(sliver),
                Arrays.asList(layer(CORE, 4 * GB, 0, 0))));
    }

    // ---- computeMaxMore ---------------------------------------------------

    @Test
    public void computeMaxMoreIsBoundedByThePhysicalDimension() {
        // 10 cores idle, 1-core layer, ample memory: 9 additional frames fit.
        assertEquals(9L,
                Maestro.computeMaxMore(freeHost(10 * CORE, 100 * GB, 0, 0), layer(CORE, GB, 0, 0)));
    }

    @Test
    public void computeMaxMoreRespectsJobMaxCores() {
        Maestro.LayerCandidate c = layer(CORE, GB, 0, 0);
        c.jobMaxCores = 3 * CORE; // room for 3 cores total
        // first frame consumes 1 core, leaving room for 2 more.
        assertEquals(2L, Maestro.computeMaxMore(freeHost(10 * CORE, 100 * GB, 0, 0), c));
    }

    @Test
    public void computeMaxMoreRespectsShowBurst() {
        Maestro.LayerCandidate c = layer(CORE, GB, 0, 0);
        c.showBurstCores = 2 * CORE; // room for 2 cores total
        assertEquals(1L, Maestro.computeMaxMore(freeHost(10 * CORE, 100 * GB, 0, 0), c));
    }

    // ---- placementScore ---------------------------------------------------
    //
    // Real E-PVM: score is the marginal rise of a convex cost
    // sum_D W_D * ( e^(after_D/total_D) - e^(before_D/total_D) )
    // with before_D = total_D - idle_D and after_D = before_D + layer.min_D.
    // Lower is better. Weights cores=1, mem=1, gpus=4, gpu_mem=1.

    /** Host with explicit idle resources (idle <= total). */
    private static Maestro.BookableHost loadedHost(int cores, long mem, int coresIdle,
            long memIdle) {
        return host("alloc", "tags", "Linux", coresIdle, memIdle, 0, 0, cores, mem, 0, 0);
    }

    @Test
    public void placementScoreOnEmptyHostIsExpFractionPerDimension() {
        // 4-core/4GB layer on an empty 4-core/4GB host: each dimension goes
        // 0 -> full, so its term is e^1 - 1; cores + mem give 2*(e-1).
        Maestro.LayerCandidate c = layer(4 * CORE, 4 * GB, 0, 0);
        double term = Math.exp(1.0) - 1.0;
        assertEquals(2 * term, Maestro.placementScore(freeHost(4 * CORE, 4 * GB, 0, 0), c), 1e-9);
    }

    @Test
    public void placementScorePrefersLargerEmptyHostForSameFrame() {
        // E-PVM is load-balancing: the same frame is a smaller fraction of a
        // bigger host, so an empty 64-core/64GB host scores LOWER (is filled
        // first) than an empty 4-core/4GB host. This is what stops big hosts
        // from sitting idle under the old absolute-stranding score.
        Maestro.LayerCandidate c = layer(4 * CORE, 4 * GB, 0, 0);
        double small = Maestro.placementScore(freeHost(4 * CORE, 4 * GB, 0, 0), c);
        double big = Maestro.placementScore(freeHost(64 * CORE, 64 * GB, 0, 0), c);
        assertTrue("bigger empty host should score lower", big < small);
        // Exact: 2*(e^(4/64) - 1) on the 64-core host.
        assertEquals(2 * (Math.exp(4.0 / 64.0) - 1.0), big, 1e-9);
    }

    @Test
    public void placementScoreRisesAsAHostFillsUp() {
        // Convexity: adding the same frame to a host that is already loaded
        // costs more than adding it to the same-size empty host, so work
        // spreads across hosts instead of piling onto one.
        Maestro.LayerCandidate c = layer(CORE, GB, 0, 0);
        double empty = Maestro.placementScore(loadedHost(8 * CORE, 8 * GB, 8 * CORE, 8 * GB), c);
        double loaded = Maestro.placementScore(loadedHost(8 * CORE, 8 * GB, 2 * CORE, 2 * GB), c);
        assertTrue("loaded host should score higher than empty", loaded > empty);
    }

    @Test
    public void placementScoreTreatsMemorySaturatedHostAsFull() {
        // A host with idle cores but nearly saturated memory sits high on the
        // memory axis, so its marginal cost is dominated by the steep e^x
        // region, far higher than a balanced host with the same idle cores.
        Maestro.LayerCandidate c = layer(CORE, GB, 0, 0);
        double balanced = Maestro.placementScore(loadedHost(8 * CORE, 8 * GB, 4 * CORE, 4 * GB), c);
        double memTight = Maestro.placementScore(loadedHost(8 * CORE, 8 * GB, 4 * CORE, 1 * GB), c);
        assertTrue("memory-tight host should score higher", memTight > balanced);
    }

    @Test
    public void placementScoreWeightsGpuDimensions() {
        // 1-core/1GB/1-gpu/1GB-gpumem layer on an empty 1-core/1GB/2-gpu/4GB
        // host. Each dimension's term is e^(add/total) - 1:
        // cores : e^1 - 1
        // mem : e^1 - 1
        // gpus : (e^0.5 - 1) * 4 (W_GPUS = 4)
        // gpu_mem : (e^0.25 - 1) * 1
        Maestro.LayerCandidate gpu = layer(CORE, GB, 1, GB);
        double expected = (Math.exp(1.0) - 1.0) + (Math.exp(1.0) - 1.0)
                + 4.0 * (Math.exp(0.5) - 1.0) + 1.0 * (Math.exp(0.25) - 1.0);
        assertEquals(expected, Maestro.placementScore(freeHost(CORE, GB, 2, 4 * GB), gpu), 1e-9);
    }

    @Test
    public void placementScoreDoesNotPenalizeGpuSurplusForNonGpuLayer() {
        // A non-GPU layer adds nothing on the GPU dimensions (add <= 0), so a
        // GPU host's idle GPUs contribute 0 to its score: GPU hosts are
        // protected from non-GPU work by grouping (has_gpu in the spec key),
        // not by the score. The score equals the cores+mem terms only.
        Maestro.LayerCandidate cpu = layer(CORE, GB, 0, 0);
        double expected = 2 * (Math.exp(1.0) - 1.0);
        assertEquals(expected, Maestro.placementScore(freeHost(CORE, GB, 4, 16 * GB), cpu), 1e-9);
    }

    // ---- EASY backfill: hostReadySeconds ----------------------------------

    @Test
    public void hostReadySecondsIsZeroWhenNoCoresNeeded() {
        // The host already has enough free cores for its reserving layer.
        assertEquals(0, Maestro.hostReadySeconds(0, Arrays.asList(new int[] {100, 30})));
        assertEquals(0, Maestro.hostReadySeconds(-100, null));
    }

    @Test
    public void hostReadySecondsReturnsCrossingProcsFinishTime() {
        // Need 2 cores' worth (200 points). Procs free at 10s (1 core) and 30s
        // (1 core); the second crosses the threshold, so the host is ready at 30s.
        List<int[]> procs = Arrays.asList(new int[] {100, 30}, new int[] {100, 10});
        assertEquals(30, Maestro.hostReadySeconds(200, procs));
    }

    @Test
    public void hostReadySecondsStopsAtFirstSufficientProc() {
        // One big proc frees 4 cores at 20s; that alone covers the 3-core need.
        List<int[]> procs = Arrays.asList(new int[] {400, 20}, new int[] {100, 5});
        assertEquals(20, Maestro.hostReadySeconds(300, procs));
    }

    @Test
    public void hostReadySecondsUnknownWhenProcsCannotFreeEnough() {
        // Procs free only 2 cores total but 5 are needed -> never ready.
        List<int[]> procs = Arrays.asList(new int[] {100, 10}, new int[] {100, 20});
        assertEquals(Integer.MAX_VALUE, Maestro.hostReadySeconds(500, procs));
    }

    @Test
    public void hostReadySecondsUnknownWhenNoProcs() {
        assertEquals(Integer.MAX_VALUE, Maestro.hostReadySeconds(100, null));
    }

    @Test
    public void hostReadySecondsUnknownWhenANeededProcHasNoEstimate() {
        // First proc (10s) frees 1 core; the next needed proc has an unknown
        // finish (MAX_VALUE) so the host's ready time is unknown, not optimistic.
        List<int[]> procs = Arrays.asList(new int[] {100, 10}, new int[] {100, Integer.MAX_VALUE});
        assertEquals(Integer.MAX_VALUE, Maestro.hostReadySeconds(200, procs));
    }

    // ---- EASY backfill: backfillFits --------------------------------------

    @Test
    public void backfillFitsWhenFrameFinishesBeforeHostIsNeeded() {
        // Worst-case frame runtime 30s, host free for its owner in 60s -> safe.
        assertTrue(Maestro.backfillFits(true, 30, 60));
        // Exactly equal is allowed (<=).
        assertTrue(Maestro.backfillFits(true, 60, 60));
    }

    @Test
    public void backfillRefusedWhenFrameOutlastsTheReservation() {
        assertFalse(Maestro.backfillFits(true, 90, 60));
    }

    @Test
    public void backfillRefusedWithoutRuntimeHistory() {
        // No estimate -> cannot bound the frame, never borrow a reserved host.
        assertFalse(Maestro.backfillFits(false, 10, 10_000));
    }

    @Test
    public void backfillRefusedWhenHostReadyTimeIsUnknown() {
        assertFalse(Maestro.backfillFits(true, 1, Integer.MAX_VALUE));
    }

    // ---- memory-driven sizing: sizeFromMemory ------------------------------

    private static final long MPC = 4L * CueUtil.GB; // the 4G/core metric

    private static Maestro.LayerCandidate grantLayer(String layerId, boolean threadable,
            int coresMin, int coresMax, long memMinKb) {
        Maestro.LayerCandidate c = layer(coresMin, memMinKb, 0, 0);
        c.layerId = layerId;
        c.threadable = threadable;
        c.layerCoresMax = coresMax;
        return c;
    }

    /** Sizes the candidate after its frames reported {@code maxRssKb} at most (0: none yet). */
    private static Map<String, long[]> resize(Maestro.LayerCandidate c, long maxRssKb) {
        c.layerMaxRssKb = maxRssKb;
        Map<String, long[]> out = new java.util.HashMap<>();
        Maestro.sizeFromMemory(Arrays.asList(c), MPC, Integer.MAX_VALUE, out);
        return out;
    }

    @Test
    public void aLayerSizesFromItsLargestRss() {
        // Declares 4G, a frame reported 18G: the layer is an 18G layer -> 5 cores,
        // and the memory Maestro packs with is the observed figure.
        long g18 = 18L * CueUtil.GB;
        Maestro.LayerCandidate c = grantLayer("hog", true, 100, 0, 4L * CueUtil.GB);
        Map<String, long[]> out = resize(c, g18);
        assertEquals(500, c.layerCoresMin);
        assertEquals(g18, c.layerMemMin);
        assertTrue(c.rssProven);
        assertArrayEquals(new long[] {500, g18}, out.get("hog"));
    }

    @Test
    public void coldLayerSizesItsCoresFromItsMemoryAsk() {
        // No rss yet: an 18G ask books 5 cores from frame one instead of
        // stranding cores at 1, and it is not probe-gated.
        long g18 = 18L * CueUtil.GB;
        Maestro.LayerCandidate c = grantLayer("cold", true, 100, 0, g18);
        Map<String, long[]> out = resize(c, 0);
        assertEquals(500, c.layerCoresMin);
        assertEquals(g18, c.layerMemMin);
        assertTrue(c.rssProven);
        assertArrayEquals(new long[] {500, g18}, out.get("cold"));
    }

    @Test
    public void sizingKeepsTheLayerAndHostCaps() {
        long g18 = 18L * CueUtil.GB;
        Maestro.LayerCandidate capped = grantLayer("capped", true, 100, 200, g18);
        resize(capped, 0);
        assertEquals(200, capped.layerCoresMin);

        Maestro.LayerCandidate big = grantLayer("big", true, 100, 0, 200L * CueUtil.GB);
        Maestro.sizeFromMemory(Arrays.asList(big), MPC, 1600, new java.util.HashMap<>());
        assertEquals(1600, big.layerCoresMin);
    }

    @Test
    public void nonThreadableLayersSizeTheirMemoryOnly() {
        long g18 = 18L * CueUtil.GB;
        Maestro.LayerCandidate cold = grantLayer("ctrl", false, 100, 0, g18);
        assertTrue(resize(cold, 0).isEmpty());
        assertEquals(100, cold.layerCoresMin);
        assertTrue(cold.rssProven); // never probed either

        Maestro.LayerCandidate seen = grantLayer("ctrl2", false, 100, 0, 2L * CueUtil.GB);
        Map<String, long[]> out = resize(seen, g18);
        assertEquals(100, seen.layerCoresMin);
        assertEquals(g18, seen.layerMemMin);
        assertEquals(g18, out.get("ctrl2")[1]);
    }

    @Test
    public void anOverDeclaredAskKeepsItsWidth() {
        // Declares 32G, really uses 2G: memory never drops below the declaration,
        // so the cores follow the declaration, as under the legacy dispatcher.
        long g32 = 32L * CueUtil.GB;
        Maestro.LayerCandidate c = grantLayer("fat", true, 100, 0, g32);
        resize(c, 2L * CueUtil.GB);
        assertEquals(800, c.layerCoresMin);
        assertEquals(g32, c.layerMemMin);
        assertTrue(c.rssProven);
    }

    @Test
    public void wideAskAboveTheMetricIsPreserved() {
        long g18 = 18L * CueUtil.GB;
        Maestro.LayerCandidate c = grantLayer("wide", true, 800, 0, g18);
        resize(c, g18);
        assertEquals(800, c.layerCoresMin);
    }

    @Test
    public void aManualLayerKeepsItsAsk() {
        // Tagged "manual": a person sizes it, as under cue-layer-man.
        long g18 = 18L * CueUtil.GB;
        Maestro.LayerCandidate c = grantLayer("hand", true, 200, 0, 2L * CueUtil.GB);
        c.manual = true;
        resize(c, g18);
        assertEquals(200, c.layerCoresMin);
        assertEquals(g18, c.layerMemMin);
        assertTrue(c.rssProven);
    }

    @Test
    public void oneCoreAskWithinOneCoresShareIsGated() {
        // cores=1 means "let the system decide": with no rss seen and an ask that
        // sizes to 1 core (2G at 4G per core), the layer probes.
        Maestro.LayerCandidate c = grantLayer("comp", true, 100, 0, 2L * CueUtil.GB);
        resize(c, 0);
        assertEquals(100, c.layerCoresMin);
        assertFalse(c.rssProven);
    }

    @Test
    public void theFirstReportReleasesTheProbe() {
        // The farm has seen it: small for real, so it runs at its ask, ungated.
        Maestro.LayerCandidate c = grantLayer("small", true, 100, 0, 2L * CueUtil.GB);
        resize(c, 2L * CueUtil.GB);
        assertEquals(100, c.layerCoresMin);
        assertTrue(c.rssProven);
    }

    @Test
    public void explicitAskAboveOneBooksAtFullSpeed() {
        // Someone sized this layer (2 cores): never gated, corrected later
        // only upward when a frame reports more.
        Maestro.LayerCandidate c = grantLayer("sized", true, 200, 0, 4L * CueUtil.GB);
        resize(c, 0);
        assertEquals(200, c.layerCoresMin);
        assertTrue(c.rssProven);
    }

    @Test
    public void metricDerivesFromTheGroupsOwnHosts() {
        // 16 cores / 56G usable = 3.5G per core; an 18G layer sizes to 5.
        long metric =
                Maestro.memPerWholeCoreKb(Arrays.asList(freeHost(1600, 56L * CueUtil.GB, 0, 0)));
        assertEquals(56L * CueUtil.GB / 16, metric);
        long g18 = 18L * CueUtil.GB;
        Maestro.LayerCandidate c = grantLayer("hog", true, 100, 0, g18);
        Maestro.sizeFromMemory(Arrays.asList(c), metric, Integer.MAX_VALUE,
                new java.util.HashMap<>());
        assertEquals(500, c.layerCoresMin);
    }

    @Test
    public void fastLayerIsReleasedAfterProbeCompletions() {
        // Its frames complete faster than the report cycle: a probe's worth of
        // successes with no rss seen releases the hold.
        Maestro.LayerCandidate c = grantLayer("fast", true, 100, 0, 2L * CueUtil.GB);
        c.frameSuccessCount = 8;
        resize(c, 0);
        assertEquals(100, c.layerCoresMin);
        assertTrue(c.rssProven);
    }

    // ---- auto memory: bookedMemKb, the rss percentile cache, the publish ----

    private static final long G = CueUtil.GB;

    /** An auto-memory layer with {@code successes} succeeded frames at {@code pctKb} percentile. */
    private static Maestro.LayerCandidate autoLayer(String layerId, long askKb, long maxRssKb,
            int successes, long pctKb) {
        Maestro.LayerCandidate c = grantLayer(layerId, true, 100, 0, askKb);
        c.layerMaxRssKb = maxRssKb;
        c.frameSuccessCount = successes;
        c.succeededRssPctKb = pctKb;
        return c;
    }

    @Test
    public void anOutlierFrameDoesNotSizeTheLayer() {
        // 20 frames at 8G and one at 500G: the percentile is 8G, the peak is 500G.
        Maestro.LayerCandidate c = autoLayer("comp", 8 * G, 500 * G, 21, 8 * G);
        assertEquals(Math.round(8 * G * 1.1), Maestro.bookedMemKb(c));
    }

    @Test
    public void autoMemorySizesBelowTheAsk() {
        Maestro.LayerCandidate c = autoLayer("fat", 32 * G, 7 * G, 8, 6 * G);
        Map<String, long[]> out = new HashMap<>();
        Maestro.sizeFromMemory(Arrays.asList(c), MPC, Integer.MAX_VALUE, out);
        long booked = Math.round(6 * G * 1.1);
        assertEquals(booked, c.layerMemMin);
        assertEquals(booked, out.get("fat")[1]);
        assertEquals(200, c.layerCoresMin); // 6.6G at 4G per core
    }

    @Test
    public void aPinnedLayerBooksExactlyItsAsk() {
        Maestro.LayerCandidate c = autoLayer("pinned", 8 * G, 500 * G, 50, 400 * G);
        c.autoMemory = false;
        Maestro.sizeFromMemory(Arrays.asList(c), MPC, Integer.MAX_VALUE, new HashMap<>());
        assertEquals(8 * G, c.layerMemMin);
        assertEquals(200, c.layerCoresMin); // cores still follow the memory
        assertTrue(c.rssProven);
    }

    @Test
    public void aPinnedOneCoreLayerIsNotProbed() {
        Maestro.LayerCandidate c = autoLayer("pinned", 2 * G, 0, 0, 0);
        c.autoMemory = false;
        resize(c, 0);
        assertEquals(100, c.layerCoresMin);
        assertTrue(c.rssProven);
    }

    @Test
    public void tooFewSuccessesKeepTheEarlyRule() {
        // Below probe_frames the percentile is ignored: the larger of ask and peak.
        Maestro.LayerCandidate c = autoLayer("young", 4 * G, 18 * G, 3, 2 * G);
        assertEquals(18 * G, Maestro.bookedMemKb(c));
        Maestro.LayerCandidate cold = autoLayer("cold", 2 * G, 0, 3, 0);
        resize(cold, 0);
        assertFalse("the probe gate stays armed", cold.rssProven);
    }

    @Test
    public void anUnknownPercentileKeepsTheEarlyRule() {
        Maestro.LayerCandidate c = autoLayer("noRss", 4 * G, 18 * G, 50, 0);
        assertEquals(18 * G, Maestro.bookedMemKb(c));
    }

    @Test
    public void percentilesRefreshOnlyWhenDue() {
        long now = 1_000_000;
        long refresh = 60_000;
        Map<String, Maestro.RssStat> cache = new HashMap<>();
        cache.put("same", new Maestro.RssStat(10, G, now - 2 * refresh));
        cache.put("young", new Maestro.RssStat(10, G, now - refresh / 2));
        cache.put("old", new Maestro.RssStat(10, G, now - refresh));
        List<Maestro.LayerCandidate> layers = Arrays.asList(autoLayer("missing", G, 0, 8, 0),
                autoLayer("same", G, 0, 10, 0), autoLayer("young", G, 0, 11, 0),
                autoLayer("old", G, 0, 11, 0), autoLayer("few", G, 0, 7, 0));
        Maestro.LayerCandidate pinned = autoLayer("pinned", G, 0, 50, 0);
        pinned.autoMemory = false;
        List<Maestro.LayerCandidate> all = new ArrayList<>(layers);
        all.add(pinned);
        assertEquals(new HashSet<>(Arrays.asList("missing", "old")),
                Maestro.rssStatsToRefresh(all, cache, now, refresh, 500));
    }

    @Test
    public void percentileRefreshesAreCappedMissingFirstThenStalest() {
        long now = 1_000_000;
        long refresh = 60_000;
        Map<String, Maestro.RssStat> cache = new HashMap<>();
        cache.put("stale", new Maestro.RssStat(10, G, now - 5 * refresh));
        cache.put("staler", new Maestro.RssStat(10, G, now - 9 * refresh));
        cache.put("due", new Maestro.RssStat(10, G, now - refresh));
        List<Maestro.LayerCandidate> layers = Arrays.asList(autoLayer("due", G, 0, 11, 0),
                autoLayer("stale", G, 0, 11, 0), autoLayer("missingA", G, 0, 8, 0),
                autoLayer("staler", G, 0, 11, 0), autoLayer("missingB", G, 0, 8, 0));
        assertEquals(new HashSet<>(Arrays.asList("missingA", "missingB")),
                Maestro.rssStatsToRefresh(layers, cache, now, refresh, 2));
        assertEquals(new HashSet<>(Arrays.asList("missingA", "missingB", "staler", "stale")),
                Maestro.rssStatsToRefresh(layers, cache, now, refresh, 4));
        assertEquals(5, Maestro.rssStatsToRefresh(layers, cache, now, refresh, 5).size());
    }

    @Test
    public void aColdCacheFillsOverSeveralTicks() throws Exception {
        Maestro s = new Maestro();
        set(s, "autoMemRefreshMaxLayers", 2);
        MaestroDao dao = mock(MaestroDao.class);
        s.setMaestroDao(dao);
        when(dao.getSucceededRssPercentile(any(), anyDouble())).thenAnswer(i -> {
            Map<String, Long> pct = new HashMap<>();
            for (Object id : (Collection<?>) i.getArgument(0))
                pct.put((String) id, 8 * G);
            return pct;
        });

        List<Maestro.CandidateRow> rows = rowsOf(autoLayer("a", G, 0, 20, 0),
                autoLayer("b", G, 0, 20, 0), autoLayer("c", G, 0, 20, 0));
        s.applyAutoMemory(rows);
        long stamped = rows.stream().filter(r -> r.row.succeededRssPctKb > 0).count();
        assertEquals("the first tick reads only the cap", 2, stamped);
        s.applyAutoMemory(rows);
        for (Maestro.CandidateRow r : rows)
            assertEquals(8 * G, r.row.succeededRssPctKb);
        verify(dao, times(2)).getSucceededRssPercentile(any(), anyDouble());
    }

    @Test
    public void onlyChangedBookedMemoryIsPublished() {
        Map<String, Long> published = new HashMap<>();
        published.put("same", 8 * G);
        published.put("moved", 8 * G);
        Map<String, Long> changes = Maestro.bookedMemChanges(
                Arrays.asList(autoLayer("same", 8 * G, 0, 0, 0),
                        autoLayer("moved", 8 * G, 10 * G, 0, 0), autoLayer("new", 4 * G, 0, 0, 0)),
                published);
        Map<String, Long> expected = new HashMap<>();
        expected.put("moved", 10 * G);
        expected.put("new", 4 * G);
        assertEquals(expected, changes);
    }

    private static List<Maestro.CandidateRow> rowsOf(Maestro.LayerCandidate... layers) {
        List<Maestro.CandidateRow> rows = new ArrayList<>();
        for (Maestro.LayerCandidate layer : layers)
            rows.add(new Maestro.CandidateRow(layer, "facility", "", ""));
        return rows;
    }

    @Test
    public void theLeaderCachesPercentilesAndPublishesOnChangeOnly() {
        Maestro s = new Maestro();
        MaestroDao dao = mock(MaestroDao.class);
        s.setMaestroDao(dao);
        Map<String, Long> pct = new HashMap<>();
        pct.put("comp", 8 * G);
        when(dao.getSucceededRssPercentile(any(), eq(0.9))).thenReturn(pct);

        Maestro.LayerCandidate tick1 = autoLayer("comp", 16 * G, 500 * G, 20, 0);
        s.applyAutoMemory(rowsOf(tick1));
        assertEquals(8 * G, tick1.succeededRssPctKb);
        Map<String, Long> booked = new HashMap<>();
        booked.put("comp", Math.round(8 * G * 1.1));
        verify(dao, times(1)).updateBookedMemory(booked);

        // Same success count, same size: no read, no write; the figure is stamped from cache.
        Maestro.LayerCandidate tick2 = autoLayer("comp", 16 * G, 500 * G, 20, 0);
        s.applyAutoMemory(rowsOf(tick2));
        assertEquals(8 * G, tick2.succeededRssPctKb);
        verify(dao, times(1)).getSucceededRssPercentile(any(), anyDouble());
        verify(dao, times(1)).updateBookedMemory(any());

        // Demotion forgets both: the next leader reads and publishes again.
        s.forgetLeaderMemory();
        s.applyAutoMemory(rowsOf(autoLayer("comp", 16 * G, 500 * G, 20, 0)));
        verify(dao, times(2)).getSucceededRssPercentile(any(), anyDouble());
        verify(dao, times(2)).updateBookedMemory(any());
    }

    @Test
    public void aFailedPercentileReadFallsBackToTheEarlyRule() {
        Maestro s = new Maestro();
        MaestroDao dao = mock(MaestroDao.class);
        s.setMaestroDao(dao);
        when(dao.getSucceededRssPercentile(any(), anyDouble()))
                .thenThrow(new org.springframework.dao.QueryTimeoutException("slow"));
        Maestro.LayerCandidate c = autoLayer("comp", 16 * G, 500 * G, 20, 0);
        s.applyAutoMemory(rowsOf(c));
        assertEquals(0, c.succeededRssPctKb);
        assertEquals(500 * G, Maestro.bookedMemKb(c));
    }

    // ---- subscription identity --------------------------------------------

    @Test
    public void showCapIsKeyedOnTheSubscriptionNotTheShow() {
        // A show with two allocations holds two subscriptions, each with its own
        // burst and its own int_cores. Sharing one in-tick counter between them
        // let whichever allocation planned first decide the other's cap.
        assertFalse("two allocations of one show must not share a key",
                Maestro.subKey("show", "allocA").equals(Maestro.subKey("show", "allocB")));
        // Same subscription, same key: the in-tick cap and the mirror agree.
        assertEquals(Maestro.subKey("show", "allocA"), Maestro.subKey("show", "allocA"));
        // Different shows on one allocation stay separate too.
        assertFalse(Maestro.subKey("showA", "alloc").equals(Maestro.subKey("showB", "alloc")));
    }

    // ---- tick liveness ----------------------------------------------------

    /**
     * A Maestro whose environment holds a malformed scheduler.* number, so the lazy pool startup on
     * the first tick throws while converting it.
     */
    private static Maestro schedulerWithBadPoolProperty() throws Exception {
        MockEnvironment env = new MockEnvironment();
        env.setProperty("maestro.enabled", "facility");
        env.setProperty("maestro.launch_pool_size", "not-a-number");
        Maestro s = new Maestro();
        Field f = Maestro.class.getDeclaredField("env");
        f.setAccessible(true);
        f.set(s, env);
        return s;
    }

    /** Reads the private tick latch; a stuck one is the failure this guards. */
    private static boolean tickLatchHeld(Maestro s) throws Exception {
        Field flag = Maestro.class.getDeclaredField("tickInFlight");
        flag.setAccessible(true);
        return ((AtomicBoolean) flag.get(s)).get();
    }

    @Test
    public void failedPoolStartupStillReleasesTheTick() throws Exception {
        // Pool startup runs inside the tick's try, so a bad property is caught and
        // the finally clears tickInFlight. Before that, the throw escaped runTick
        // with the flag still set, and every later tick returned at the CAS: the
        // scheduler stopped booking, and stopped logging, for the life of the JVM.
        Maestro s = schedulerWithBadPoolProperty();
        s.runTick();
        assertFalse("a failed tick must leave the latch clear", tickLatchHeld(s));
    }

    @Test
    public void aLaterTickStillRunsAfterAFailedOne() throws Exception {
        // The liveness consequence: tick N+1 must still reach its work and leave
        // the latch clear in turn.
        Maestro s = schedulerWithBadPoolProperty();
        s.runTick();
        s.runTick();
        assertFalse("the latch must stay clear across repeated failures", tickLatchHeld(s));
    }

    // ---- pins ---------------------------------------------------------------

    private static Maestro.BookableHost specHost(String id, String tags) {
        Maestro.BookableHost h = host("alloc", tags + " host" + id, "rhel9", 8 * CORE, 32 * GB, 0,
                0, 8 * CORE, 32 * GB, 0, 0);
        h.hostId = id;
        h.hostName = "host" + id;
        h.pkFacility = "fac";
        return h;
    }

    private static Maestro.LayerCandidate pinnedLayer(String layerId, int waiting) {
        Maestro.LayerCandidate c = layer(CORE, 512L << 10, 0, 0);
        c.layerId = layerId;
        c.waitingFrameCount = waiting;
        return c;
    }

    @Test
    public void addPinnedSkipsLayersTheGroupHasAndVisitsOnlyIdlePins() {
        Maestro.BookableHost a = specHost("a", "general");
        Maestro.BookableHost b = specHost("b", "general");
        b.coresIdle = 0;
        Maestro.LayerCandidate already = pinnedLayer("L1", 10);
        List<Maestro.LayerCandidate> candidates = new ArrayList<>(Arrays.asList(already));
        Maestro.LayerCandidate dup = pinnedLayer("L1", 10);
        Maestro.LayerCandidate pinned = pinnedLayer("L4", 10);
        for (Maestro.LayerCandidate c : Arrays.asList(dup, pinned)) {
            c.pinnedHosts = new ArrayList<>(Arrays.asList(a, b));
            c.pinnedIds = new HashSet<>(Arrays.asList("a", "b"));
        }
        Maestro.addPinned(candidates, Arrays.asList(dup, pinned), Arrays.asList(a));
        assertEquals(2, candidates.size());
        assertSame(already, candidates.get(0));
        assertSame(pinned, candidates.get(1));
        assertEquals(Arrays.asList(a), pinned.pinnedIdle);
        assertNull(already.pinnedIdle);
        // A pinned candidate wants only its own hosts; an unpinned one wants any.
        Maestro.BookableHost other = specHost("z", "general");
        assertTrue(Maestro.pinsAllow(pinned, a));
        assertFalse(Maestro.pinsAllow(pinned, other));
        assertTrue(Maestro.pinsAllow(already, other));
        assertTrue(
                Maestro.namesSpecTag("general | hosta", new HashSet<>(Arrays.asList("general"))));
        assertFalse(Maestro.namesSpecTag("hosta | hostb", new HashSet<>(Arrays.asList("general"))));
    }

    // ---- the slot draw and the tick-wide backlog --------------------------

    private static Maestro.LayerCandidate candidate(String layerId, int priority, int waiting) {
        Maestro.LayerCandidate c = new Maestro.LayerCandidate();
        c.layerId = layerId;
        c.jobId = "job-" + layerId;
        c.priority = priority;
        c.waitingFrameCount = waiting;
        return c;
    }

    @Test
    public void priorityWeighsAsItsPowerOfOneAndAHalf() {
        assertEquals(1.0, Maestro.lotteryWeight(candidate("a", 0, 1)), 1e-9);
        assertEquals(1.0, Maestro.lotteryWeight(candidate("a", 1, 1)), 1e-9);
        assertEquals(8.0, Maestro.lotteryWeight(candidate("a", 4, 1)), 1e-9);
        assertEquals(1000.0, Maestro.lotteryWeight(candidate("a", 100, 1)), 1e-9);
    }

    @Test
    public void aJobsLayersShareItsWeight() {
        // Priority is a job's: a one-layer job at 16 (weight 64) against an
        // eight-layer job at 4 (weight 8) draws 64 to 8, not 64 to 64. Bands:
        // [0,64) then eight of 1.
        List<Maestro.LayerCandidate> active = new ArrayList<>();
        active.add(candidate("hi", 16, 1));
        for (int i = 0; i < 8; i++) {
            Maestro.LayerCandidate c = candidate("lo" + i, 4, 1);
            c.jobId = "lo";
            active.add(c);
        }
        Maestro.stampDrawWeights(active);
        Maestro.LayerCandidate head = active.get(0);
        assertEquals(72.0, Maestro.headWeight(active, head), 1e-9);
        assertEquals(0, Maestro.drawSlot(active, head, 63.9));
        assertEquals(1, Maestro.drawSlot(active, head, 64));
        assertEquals(2, Maestro.drawSlot(active, head, 65));
        assertEquals(8, Maestro.drawSlot(active, head, 71.9));
    }

    @Test
    public void aSlotGoesToTheCandidateWhoseWeightBandHoldsTheDraw() {
        // Weights 8, 27, 1 (priorities 4, 9, 0: a priority of zero weighs one,
        // like the query's GREATEST). Bands laid end to end in list order:
        // [0,8) [8,35) [35,36); a draw past the last band stays on the last
        // candidate.
        List<Maestro.LayerCandidate> active =
                Arrays.asList(candidate("a", 4, 1), candidate("b", 9, 1), candidate("c", 0, 1));
        Maestro.stampDrawWeights(active);
        Maestro.LayerCandidate head = active.get(0);
        assertEquals(36.0, Maestro.headWeight(active, head), 1e-9);
        assertEquals(0, Maestro.drawSlot(active, head, 0));
        assertEquals(0, Maestro.drawSlot(active, head, 7.9));
        assertEquals(1, Maestro.drawSlot(active, head, 8));
        assertEquals(1, Maestro.drawSlot(active, head, 34.9));
        assertEquals(2, Maestro.drawSlot(active, head, 35));
        assertEquals(2, Maestro.drawSlot(active, head, 100));
    }

    @Test
    public void aLayerPlannedInAnEarlierGroupKeepsOnlyItsRemainder() {
        Maestro.LayerCandidate planned = candidate("a", 100, 10);
        planned.placedThisTick = true;
        Maestro.LayerCandidate fresh = candidate("b", 100, 7);
        Map<String, Integer> plannedByLayer = new HashMap<>();
        plannedByLayer.put("a", 4);
        Set<String> seen = new HashSet<>();
        Maestro.takeTickWideRemainder(Arrays.asList(planned, fresh), plannedByLayer, seen);
        assertEquals("the frames planned in the earlier group are gone", 6,
                planned.waitingFrameCount);
        assertEquals("an unplanned layer keeps its whole backlog", 7, fresh.waitingFrameCount);
        assertFalse("the placement flag starts the group clear", planned.placedThisTick);
        assertEquals(new HashSet<>(Arrays.asList("a", "b")), seen);
    }

    // ---- subscription size: the lowest-tier show draws first --------------

    /**
     * A candidate of show {@code show} with {@code cores} in use on a subscription of {@code size}.
     */
    private static Maestro.LayerCandidate showCandidate(String layerId, String show, int size,
            int cores, int priority) {
        Maestro.LayerCandidate showCandidate = candidate(layerId, priority, 10);
        showCandidate.showId = show;
        showCandidate.showKey = show + "\talloc";
        showCandidate.showSizeCores = size;
        showCandidate.showCoresInUse = cores;
        return showCandidate;
    }

    @Test
    public void showTierMirrorsTheDatabaseTierFunction() {
        Map<String, Integer> used = new HashMap<>();
        // cores over size
        assertEquals(0.5, Maestro.showTier(showCandidate("a", "s", 200, 100, 1), used), 1e-12);
        // running nothing: minus the size, below every running show
        assertEquals(-200.0, Maestro.showTier(showCandidate("a", "s", 200, 0, 1), used), 1e-12);
        // no size: cores (in cores, not points) plus one
        assertEquals(4.0, Maestro.showTier(showCandidate("a", "s", 0, 300, 1), used), 1e-12);
        // the tick-wide map, not the tick-start snapshot, once the show placed
        used.put("s\talloc", 300);
        assertEquals(1.5, Maestro.showTier(showCandidate("a", "s", 200, 100, 1), used), 1e-12);
    }

    @Test
    public void theSlotGoesToTheShowFurthestUnderItsSize() {
        // A holds 80 of its 100 (tier 0.8), B 60 of its 300 (tier 0.2): every
        // draw goes to B, even against A's far higher priority.
        List<Maestro.LayerCandidate> active = Arrays.asList(showCandidate("a", "A", 100, 80, 1000),
                showCandidate("b", "B", 300, 60, 1));
        Maestro.stampDrawWeights(active);
        Maestro.LayerCandidate head = Maestro.stampTiers(active, new HashMap<>());
        assertSame(active.get(1), head);
        assertEquals("the draw ranges over B's weight only", 1, Maestro.headWeight(active, head),
                1e-9);
        for (long ticket = 0; ticket < 1000; ticket++)
            assertEquals(1, Maestro.drawSlot(active, head, ticket));
    }

    @Test
    public void insideTheLowestTierPriorityDecides() {
        // Two layers of B share its tier: the lottery splits by priority.
        List<Maestro.LayerCandidate> active = Arrays.asList(showCandidate("a", "A", 100, 80, 50),
                showCandidate("b1", "B", 300, 60, 4), showCandidate("b2", "B", 300, 60, 9));
        Maestro.stampDrawWeights(active);
        Maestro.LayerCandidate head = Maestro.stampTiers(active, new HashMap<>());
        assertEquals(35, Maestro.headWeight(active, head), 1e-9);
        assertEquals(1, Maestro.drawSlot(active, head, 0));
        assertEquals(1, Maestro.drawSlot(active, head, 7.9));
        assertEquals(2, Maestro.drawSlot(active, head, 8));
        assertEquals(2, Maestro.drawSlot(active, head, 34.9));
    }

    @Test
    public void aPlacementMovesItsShowBeforeTheNextDraw() {
        // B starts lower; once this tick's placements lift it past A, A draws.
        Map<String, Integer> used = new HashMap<>();
        List<Maestro.LayerCandidate> active = Arrays.asList(showCandidate("a", "A", 100, 50, 1),
                showCandidate("b", "B", 100, 20, 1));
        Maestro.stampDrawWeights(active);
        assertEquals(1, Maestro.drawSlot(active, Maestro.stampTiers(active, used), 0));
        used.put("B\talloc", 70);
        assertEquals(0, Maestro.drawSlot(active, Maestro.stampTiers(active, used), 0));
    }

    private static Maestro.LayerCandidate other() {
        Maestro.LayerCandidate o = layer(CORE, GB, 0, 0);
        o.layerId = "other";
        o.jobId = "otherJob";
        o.rssProven = true;
        return o;
    }

    /** Whether some candidate other than c could still use h, as the soft cap asks it. */
    private static boolean othersWant(Maestro s, Maestro.BookableHost h, Maestro.LayerCandidate c,
            Maestro.LayerCandidate o) throws Exception {
        Method m = null;
        for (Method x : Maestro.class.getDeclaredMethods())
            if (x.getName().equals("othersWant"))
                m = x;
        m.setAccessible(true);
        return (Boolean) m.invoke(s, h, c, Arrays.asList(c, o), "alloc", new HashMap<>(),
                new HashMap<>(), new HashMap<>(), new HashMap<>(), new HashMap<>());
    }

    @Test
    public void theSoftCapYieldsToWantersOfLowerPriorityOnly() throws Exception {
        // The cap spreads a layer among its peers; work the draw ranks below
        // it does not hold the host against it.
        Maestro.LayerCandidate c = layer(CORE, GB, 0, 0);
        Maestro.LayerCandidate o = other();
        Maestro s = new Maestro();
        o.priority = c.priority;
        assertTrue(othersWant(s, freeHost(16 * CORE, 32 * GB, 0, 0), c, o));
        o.priority = c.priority + 1;
        assertTrue(othersWant(s, freeHost(16 * CORE, 32 * GB, 0, 0), c, o));
        o.priority = c.priority - 1;
        assertFalse(othersWant(s, freeHost(16 * CORE, 32 * GB, 0, 0), c, o));
    }

    @Test
    public void aShowThatCanPlaceNothingYieldsToTheNextTier() {
        // B, the lowest tier, left the draw (capped or no host): A takes the slot.
        List<Maestro.LayerCandidate> active = new ArrayList<>(Arrays
                .asList(showCandidate("a", "A", 100, 80, 1), showCandidate("b", "B", 300, 60, 1)));
        active.remove(1);
        Maestro.stampDrawWeights(active);
        Maestro.LayerCandidate head = Maestro.stampTiers(active, new HashMap<>());
        assertEquals(1, Maestro.headWeight(active, head), 1e-9);
        assertEquals(0, Maestro.drawSlot(active, head, 0));
    }

    // ---- the commit chunks and the leader ---------------------------------

    private static FrameBooking bookingOn(String hostId) {
        VirtualProc p = new VirtualProc();
        p.hostId = hostId;
        return new FrameBooking(new DispatchFrame(), p);
    }

    @Test
    public void aChunkNeverSplitsAHost() {
        // 3 on host a, 499 on host b, 2 on host c: the cut at commitChunkFrames
        // falls inside host b and moves to its last booking.
        List<FrameBooking> planned = new ArrayList<>();
        for (int i = 0; i < 3; i++)
            planned.add(bookingOn("a"));
        for (int i = 0; i < 499; i++)
            planned.add(bookingOn("b"));
        for (int i = 0; i < 2; i++)
            planned.add(bookingOn("c"));
        int end = Maestro.chunkEnd(planned, 0);
        assertEquals(502, end);
        assertEquals("the next chunk starts on a new host", "c", planned.get(end).proc.hostId);
        assertEquals(504, Maestro.chunkEnd(planned, end));
    }

    private static void set(Maestro s, String field, Object value) throws Exception {
        Field f = Maestro.class.getDeclaredField(field);
        f.setAccessible(true);
        f.set(s, value);
    }

    /**
     * A Maestro whose lock connection is the given one and whose transaction template runs its
     * callbacks straight through a mocked manager, so a chunk that reaches the commit really calls
     * the batch start.
     */
    private static Maestro schedulerWithLeaderConn(Connection conn) throws Exception {
        Maestro s = new Maestro();
        s.setMaestroDao(new MaestroDaoJdbc(new MockEnvironment()));
        set(s, "leaderConn", conn);
        set(s, "transactionManager", mock(PlatformTransactionManager.class));
        return s;
    }

    @Test
    public void aLeaderThatLostTheLockCommitsNoFurtherChunk() throws Exception {
        Connection lost = mock(Connection.class);
        // A closed connection is a definite loss: the session, and with it the
        // advisory lock, is gone. No probe tolerance applies.
        when(lost.isClosed()).thenReturn(true);
        when(lost.isValid(anyInt())).thenReturn(false);
        when(lost.prepareStatement(anyString())).thenReturn(mock(PreparedStatement.class));
        Maestro s = schedulerWithLeaderConn(lost);
        DispatchSupport support = mock(DispatchSupport.class);
        s.setDispatchSupport(support);
        List<FrameBooking> committed = s.commitInChunks(Arrays.asList(bookingOn("a")));
        assertTrue("nothing commits without the lock", committed.isEmpty());
        verify(support, never()).startFramesAndProcsBatch(any());
    }

    @Test
    public void aLeaderThatHoldsTheLockCommitsTheChunk() throws Exception {
        Connection held = mock(Connection.class);
        when(held.isValid(anyInt())).thenReturn(true);
        Maestro s = schedulerWithLeaderConn(held);
        DispatchSupport support = mock(DispatchSupport.class);
        s.setDispatchSupport(support);
        s.commitInChunks(Arrays.asList(bookingOn("a")));
        verify(support).startFramesAndProcsBatch(any());
    }

    @SuppressWarnings("unchecked")
    private static Map<String, Object> map(Maestro s, String field) throws Exception {
        Field f = Maestro.class.getDeclaredField(field);
        f.setAccessible(true);
        return (Map<String, Object>) f.get(s);
    }

    @Test
    public void aLostLockTakesThePlannersMemoryWithIt() throws Exception {
        Maestro s = schedulerWithLeaderConn(null);
        String[] fields = {"reservations", "blockedDebtMs", "lastSeenMs", "warmthByHostLayer",
                "bookingsByHost"};
        for (String f : fields)
            map(s, f).put("stale", f.equals("reservations") ? null : Long.valueOf(1L));
        s.demote();
        for (String f : fields)
            assertTrue(f + " must not outlive the lock", map(s, f).isEmpty());
    }

    // ---- the launch of one booking ----------------------------------------

    @Test
    public void anUnknownLaunchOutcomeIsResolvedBeforeAnyRelease() {
        Maestro s = new Maestro();
        DispatchSupport support = mock(DispatchSupport.class);
        RqdClient rqd = mock(RqdClient.class);
        s.setDispatchSupport(support);
        s.setRqdClient(rqd);
        FrameBooking fb = bookingOn("a");
        doThrow(new RqdLaunchUnknownOutcomeException("deadline", null)).when(support)
                .runFrame(any(), any());
        s.launchOne(fb);
        verify(support).resolveUnknownLaunchOutcomeAsync(fb.proc, fb.frame);
        verify(support, never()).unbookProc(any());
        verify(support, never()).clearFrame(any());
        verify(rqd, never()).killFrame(any(VirtualProc.class), any());
    }

    @Test
    public void aDefiniteLaunchFailureRollsTheBookingBack() {
        Maestro s = new Maestro();
        DispatchSupport support = mock(DispatchSupport.class);
        RqdClient rqd = mock(RqdClient.class);
        s.setDispatchSupport(support);
        s.setRqdClient(rqd);
        FrameBooking fb = bookingOn("a");
        doThrow(new DispatcherException("refused")).when(support).runFrame(any(), any());
        when(support.clearFrame(fb.frame)).thenReturn(true);
        s.launchOne(fb);
        verify(support, never()).resolveUnknownLaunchOutcomeAsync(any(), any());
        InOrder release = inOrder(support, rqd);
        release.verify(support).unbookProc(fb.proc);
        release.verify(support).clearFrame(fb.frame);
        release.verify(rqd).killFrame(eq(fb.proc), any());
    }

    // ---- the second review pass: each finding with the test that failed first ----

    @SuppressWarnings("unchecked")
    private static Map<String, long[]> deltas(Maestro s, String field) throws Exception {
        Field f = Maestro.class.getDeclaredField(field);
        f.setAccessible(true);
        return (Map<String, long[]>) f.get(s);
    }

    @Test
    public void aFailedChunkLeavesNoDeltasForTheNext() throws Exception {
        // A flush that throws inside the chunk's transaction leaves the deltas
        // it had not drained in the buffers; they must not be credited by the
        // next chunk to procs that never existed.
        Connection held = mock(Connection.class);
        when(held.isValid(anyInt())).thenReturn(true);
        Maestro s = schedulerWithLeaderConn(held);
        DispatchSupport support = mock(DispatchSupport.class);
        when(support.startFramesAndProcsBatch(any()))
                .thenThrow(new RuntimeException("flush deadlock"));
        s.setDispatchSupport(support);
        String[] buffers = {"subDeltas", "layerDeltas", "jobDeltas"};
        for (String b : buffers)
            deltas(s, b).put("left by the failed flush", new long[] {1, 2});
        assertTrue(s.commitInChunks(Arrays.asList(bookingOn("a"))).isEmpty());
        for (String b : buffers)
            assertTrue(b + " must not reach the next chunk", deltas(s, b).isEmpty());
    }

    @Test
    @SuppressWarnings("unchecked")
    public void aLockLostBetweenChunksStopsAtTheBoundaryAndDemotes() throws Exception {
        Connection conn = mock(Connection.class);
        // The connection closes between the chunks: a definite loss, which
        // demotes at the next boundary with no probe tolerance.
        when(conn.isClosed()).thenReturn(false, true);
        when(conn.isValid(anyInt())).thenReturn(true, false);
        when(conn.prepareStatement(anyString())).thenReturn(mock(PreparedStatement.class));
        Maestro s = schedulerWithLeaderConn(conn);
        DispatchSupport support = mock(DispatchSupport.class);
        s.setDispatchSupport(support);
        map(s, "reservations").put("stale", null);
        List<FrameBooking> planned = new ArrayList<>();
        for (int i = 0; i < 3; i++)
            planned.add(bookingOn("a"));
        for (int i = 0; i < 499; i++)
            planned.add(bookingOn("b"));
        for (int i = 0; i < 2; i++)
            planned.add(bookingOn("c"));
        s.commitInChunks(planned);
        ArgumentCaptor<List<FrameBooking>> chunk = ArgumentCaptor.forClass(List.class);
        verify(support, times(1)).startFramesAndProcsBatch(chunk.capture());
        assertEquals("the first chunk, whole, before the lock went", 502, chunk.getValue().size());
        assertTrue("the memory went with the lock", map(s, "reservations").isEmpty());
    }

    @Test
    public void aSingleProbeMissKeepsTheLockAndTheMemory() throws Exception {
        // isValid times out once on a loaded server, then recovers. One blip
        // must not cost the leadership and every live reservation.
        Connection conn = mock(Connection.class);
        when(conn.isValid(anyInt())).thenReturn(false, true);
        Maestro s = schedulerWithLeaderConn(conn);
        DispatchSupport support = mock(DispatchSupport.class);
        s.setDispatchSupport(support);
        map(s, "reservations").put("mine", null);
        List<FrameBooking> planned = new ArrayList<>();
        for (int i = 0; i < 500; i++)
            planned.add(bookingOn("a"));
        planned.add(bookingOn("b"));
        s.commitInChunks(planned);
        verify(support, times(2)).startFramesAndProcsBatch(any());
        assertEquals("one miss keeps the planner's memory", 1, map(s, "reservations").size());
    }

    @Test
    public void twoConsecutiveProbeMissesDemote() throws Exception {
        Connection conn = mock(Connection.class);
        when(conn.isValid(anyInt())).thenReturn(false, false);
        when(conn.prepareStatement(anyString())).thenReturn(mock(PreparedStatement.class));
        Maestro s = schedulerWithLeaderConn(conn);
        DispatchSupport support = mock(DispatchSupport.class);
        s.setDispatchSupport(support);
        map(s, "reservations").put("stale", null);
        List<FrameBooking> planned = new ArrayList<>();
        for (int i = 0; i < 500; i++)
            planned.add(bookingOn("a"));
        planned.add(bookingOn("b"));
        s.commitInChunks(planned);
        verify(support, times(1)).startFramesAndProcsBatch(any());
        assertTrue("the second consecutive miss demotes", map(s, "reservations").isEmpty());
    }

    @Test
    public void onShutdownLeavesThePlannersMemoryToTheTickThread() throws Exception {
        Maestro s = schedulerWithLeaderConn(null);
        map(s, "reservations").put("mine", null);
        s.onShutdown();
        assertEquals("the shutdown thread never touches the tick's maps", 1,
                map(s, "reservations").size());
    }

    @Test
    public void onShutdownWaitsForTheTickInFlight() throws Exception {
        Maestro s = schedulerWithLeaderConn(null);
        Field f = Maestro.class.getDeclaredField("tickInFlight");
        f.setAccessible(true);
        AtomicBoolean inFlight = (AtomicBoolean) f.get(s);
        inFlight.set(true);
        Thread tick = new Thread(() -> {
            try {
                Thread.sleep(300);
            } catch (InterruptedException e) {
                Thread.currentThread().interrupt();
            }
            inFlight.set(false);
        });
        long t0 = System.currentTimeMillis();
        tick.start();
        s.onShutdown();
        assertFalse("shutdown returned only after the tick ended", inFlight.get());
        assertTrue("shutdown waited for the tick to end", System.currentTimeMillis() - t0 >= 250);
        tick.join();
    }

    @Test
    public void aTickThatRacesTheShutdownTakesNoLeadership() throws Exception {
        // The shutdown thread released the lock; the tick in flight must not
        // take it back on a fresh connection and commit into the JVM going down.
        Connection fresh = mock(Connection.class);
        when(fresh.isValid(anyInt())).thenReturn(true);
        when(fresh.prepareStatement(anyString())).thenReturn(mock(PreparedStatement.class));
        Maestro s = schedulerWithLeaderConn(null);
        DispatchSupport support = mock(DispatchSupport.class);
        s.setDispatchSupport(support);
        s.onShutdown();
        assertFalse("no leadership while shutting down", s.ensureLeadership());
        set(s, "leaderConn", fresh);
        assertTrue(s.commitInChunks(Arrays.asList(bookingOn("a"))).isEmpty());
        verify(support, never()).startFramesAndProcsBatch(any());
    }

    @Test
    public void anUnknownLaunchOutcomeWhoseResolutionFailsKeepsTheBooking() {
        Maestro s = new Maestro();
        DispatchSupport support = mock(DispatchSupport.class);
        RqdClient rqd = mock(RqdClient.class);
        s.setDispatchSupport(support);
        s.setRqdClient(rqd);
        FrameBooking fb = bookingOn("a");
        doThrow(new RqdLaunchUnknownOutcomeException("deadline", null)).when(support)
                .runFrame(any(), any());
        doThrow(new RuntimeException("rqd unreachable")).when(support)
                .resolveUnknownLaunchOutcomeAsync(any(), any());
        s.launchOne(fb);
        verify(support, never()).unbookProc(any());
        verify(support, never()).clearFrame(any());
        verify(rqd, never()).killFrame(any(VirtualProc.class), any());
    }

    @Test
    public void aLaunchThatWaitedTooLongIsRolledBackUnsent() {
        // Past half the orphan age the maintenance pass may have released the
        // proc and the frame may run elsewhere: never sent, never killed.
        Maestro s = new Maestro();
        DispatchSupport support = mock(DispatchSupport.class);
        RqdClient rqd = mock(RqdClient.class);
        s.setDispatchSupport(support);
        s.setRqdClient(rqd);
        FrameBooking fb = bookingOn("a");
        when(support.clearFrame(fb.frame)).thenReturn(true);
        fb.committedMs = System.currentTimeMillis() - s.launchMaxAgeMs - 1000;
        s.launchOne(fb);
        verify(support, never()).runFrame(any(), any());
        verify(support).unbookProc(fb.proc);
        verify(support).clearFrame(fb.frame);
        verify(rqd, never()).killFrame(any(VirtualProc.class), any());
        assertTrue("the bound stays inside the orphan age",
                s.launchMaxAgeMs < ProcDao.DEFAULT_ORPHAN_AGE_SECONDS * 1000L);
    }

    @Test
    public void launchQueueBoundFollowsTheOrphanAgeProperty() {
        MockEnvironment env = new MockEnvironment();
        assertEquals(ProcDao.DEFAULT_ORPHAN_AGE_SECONDS * 1000L / 2, Maestro.launchMaxAgeMs(env));
        env.setProperty(ProcDao.ORPHAN_AGE_PROPERTY, "900");
        assertEquals(450_000L, Maestro.launchMaxAgeMs(env));
        assertEquals(ProcDao.DEFAULT_ORPHAN_AGE_SECONDS * 1000L / 2, Maestro.launchMaxAgeMs(null));
    }

    @Test
    public void aBookingOnAHostWhoseLaunchBreakerOpenedIsRolledBackUnsent() {
        Maestro s = new Maestro();
        DispatchSupport support = mock(DispatchSupport.class);
        RqdClient rqd = mock(RqdClient.class);
        s.setDispatchSupport(support);
        s.setRqdClient(rqd);
        FrameBooking fb = bookingOn("a");
        fb.proc.hostName = "slow-host";
        when(rqd.isLaunchBreakerOpen("slow-host")).thenReturn(true);
        when(support.clearFrame(fb.frame)).thenReturn(true);
        s.launchOne(fb);
        verify(support, never()).runFrame(any(), any());
        verify(support).unbookProc(fb.proc);
        verify(support).clearFrame(fb.frame);
        verify(rqd, never()).killFrame(any(VirtualProc.class), any());
    }

    @Test
    public void aRollbackWhoseClearMissedNeverKills() {
        // The clear matched no row: the frame moved on to another run, and a
        // kill addressed by host and frame would hit that run.
        Maestro s = new Maestro();
        DispatchSupport support = mock(DispatchSupport.class);
        RqdClient rqd = mock(RqdClient.class);
        s.setDispatchSupport(support);
        s.setRqdClient(rqd);
        FrameBooking fb = bookingOn("a");
        doThrow(new DispatcherException("refused")).when(support).runFrame(any(), any());
        when(support.clearFrame(fb.frame)).thenReturn(false);
        s.launchOne(fb);
        verify(support).unbookProc(fb.proc);
        verify(rqd, never()).killFrame(any(VirtualProc.class), any());
    }

    @Test
    public void aCutOnAHostBoundaryDoesNotExtend() {
        List<FrameBooking> planned = new ArrayList<>();
        for (int i = 0; i < Maestro.commitChunkFrames; i++)
            planned.add(bookingOn("a"));
        planned.add(bookingOn("b"));
        assertEquals(Maestro.commitChunkFrames, Maestro.chunkEnd(planned, 0));
        List<FrameBooking> one = new ArrayList<>();
        for (int i = 0; i < 1200; i++)
            one.add(bookingOn("a"));
        assertEquals("one host is one chunk however large", 1200, Maestro.chunkEnd(one, 0));
    }

    @Test
    public void aLayerThatBookedItsWholeBacklogEntersWithNothing() {
        Maestro.LayerCandidate c = candidate("a", 100, 10);
        Map<String, Integer> plannedByLayer = new HashMap<>();
        plannedByLayer.put("a", 10);
        Maestro.takeTickWideRemainder(Arrays.asList(c), plannedByLayer, new HashSet<>());
        assertEquals(0, c.waitingFrameCount);
    }

    private static QueuedFrameCompletion completionOn(String hostId, String layerId) {
        VirtualProc p = new VirtualProc();
        p.hostId = hostId;
        p.layerId = layerId;
        p.coresReserved = 100;
        DispatchFrame f = new DispatchFrame();
        f.show = "show";
        return new QueuedFrameCompletion(FrameCompleteReport.getDefaultInstance(), p,
                new DispatchJob(), new LayerDetail(), new FrameDetail(), f, FrameState.SUCCEEDED,
                0);
    }

    /** A Maestro whose drain wins every stop and hands the post-ops to a mocked handler. */
    private static Maestro drainingScheduler(Connection conn) throws Exception {
        Maestro s = schedulerWithLeaderConn(conn);
        DispatchSupport support = mock(DispatchSupport.class);
        when(support.stopFramesBatch(any())).thenAnswer(i -> {
            boolean[] won = new boolean[((List<?>) i.getArgument(0)).size()];
            java.util.Arrays.fill(won, true);
            return won;
        });
        s.setDispatchSupport(support);
        s.setFrameCompleteHandler(mock(FrameCompleteHandler.class));
        set(s, "localityWindowFrames", 64);
        return s;
    }

    @Test
    public void aStandbyDrainStampsNoWarmth() throws Exception {
        MaestroCompletionQueue.drain();
        Maestro s = drainingScheduler(null);
        MaestroCompletionQueue.offer(completionOn("h", "l"));
        s.drainResolvedCompletions();
        assertTrue("a standby has no odometer to stamp against",
                map(s, "warmthByHostLayer").isEmpty());
    }

    @Test
    public void theLeadersDrainStampsWarmth() throws Exception {
        MaestroCompletionQueue.drain();
        Maestro s = drainingScheduler(mock(Connection.class));
        MaestroCompletionQueue.offer(completionOn("h", "l"));
        s.drainResolvedCompletions();
        assertTrue(map(s, "warmthByHostLayer").containsKey("h|l"));
    }

    @Test
    @SuppressWarnings("unchecked")
    public void aDeletedLayerCostsOnlyItsOwnSlice() throws Exception {
        // Two layers vanish mid-tick on the host (their frame reads throw): the
        // third still plans, and the two failures are counted once for the tick,
        // not warned per layer.
        Maestro s = new Maestro();
        set(s, "env", new MockEnvironment());
        ExecutorService pool = Executors.newFixedThreadPool(1);
        set(s, "readPool", pool);
        try {
            HostManager hosts = mock(HostManager.class);
            when(hosts.getDispatchHost("host1")).thenReturn(new DispatchHost());
            DispatchSupport support = mock(DispatchSupport.class);
            when(support.findNextDispatchFrames(eq("gone"), anyInt()))
                    .thenThrow(new RuntimeException("no such layer"));
            when(support.findNextDispatchFrames(eq("gone2"), anyInt()))
                    .thenThrow(new RuntimeException("no such layer"));
            when(support.findNextDispatchFrames(eq("good"), anyInt())).thenReturn(frames(3));
            Dispatcher dispatcher = mock(Dispatcher.class);
            when(dispatcher.planHost(any(), anyInt(), anyLong(), anyList()))
                    .thenReturn(Arrays.asList(bookingOn("host1")));
            s.setHostManager(hosts);
            s.setDispatchSupport(support);
            s.setDispatcher(dispatcher);
            ((Map<String, List<String>>) (Map<?, ?>) map(s, "plannedByHost")).put("host1",
                    new ArrayList<>(Arrays.asList("gone", "good", "gone2")));
            Map<String, Integer> wanted =
                    (Map<String, Integer>) (Map<?, ?>) map(s, "plannedFramesByLayer");
            wanted.put("gone", 3);
            wanted.put("good", 3);
            wanted.put("gone2", 3);
            List<FrameBooking> planned = s.planBookings();
            assertEquals("the host's other layer stands", 1, planned.size());
            Field f = Maestro.class.getDeclaredField("summaryPlanFailures");
            f.setAccessible(true);
            assertEquals("both failures counted for the tick's one report", 2, f.getInt(s));
        } finally {
            pool.shutdownNow();
        }
    }

    // ---- the grant ----------------------------------------------------------

    @Test
    @SuppressWarnings("unchecked")
    public void aSliceIsPlannedAtItsOwnCores() throws Exception {
        Maestro s = new Maestro();
        set(s, "env", new MockEnvironment());
        ExecutorService pool = Executors.newFixedThreadPool(1);
        set(s, "readPool", pool);
        try {
            HostManager hosts = mock(HostManager.class);
            when(hosts.getDispatchHost("host1")).thenReturn(new DispatchHost());
            DispatchSupport support = mock(DispatchSupport.class);
            when(support.findNextDispatchFrames(eq("wide"), eq(5))).thenReturn(frames(5));
            Dispatcher dispatcher = mock(Dispatcher.class);
            when(dispatcher.planHost(any(), eq(1600), anyLong(),
                    argThat((List<DispatchFrame> l) -> l.size() == 5)))
                            .thenReturn(Arrays.asList(bookingOn("host1")));
            s.setHostManager(hosts);
            s.setDispatchSupport(support);
            s.setDispatcher(dispatcher);
            ((Map<String, List<String>>) (Map<?, ?>) map(s, "plannedByHost")).put("host1",
                    new ArrayList<>(Arrays.asList("wide")));
            ((Map<String, List<int[]>>) (Map<?, ?>) map(s, "planSliceByHostLayer"))
                    .put("host1|wide", new ArrayList<>(Arrays.asList(new int[] {0, 5, 1600})));
            ((Map<String, Integer>) (Map<?, ?>) map(s, "plannedFramesByLayer")).put("wide", 5);
            assertEquals(1, s.planBookings().size());
        } finally {
            pool.shutdownNow();
        }
    }

    @Test
    @SuppressWarnings("unchecked")
    public void aLayerIsReadOnceAndSlicedAmongItsHosts() throws Exception {
        // Two hosts plan the same layer: one read of all eight frames the placements
        // accounted for, then each host gets its own disjoint slice of it.
        Maestro s = new Maestro();
        set(s, "env", new MockEnvironment());
        ExecutorService pool = Executors.newFixedThreadPool(2);
        set(s, "readPool", pool);
        try {
            HostManager hosts = mock(HostManager.class);
            when(hosts.getDispatchHost(anyString())).thenReturn(new DispatchHost());
            List<DispatchFrame> read = frames(8);
            DispatchSupport support = mock(DispatchSupport.class);
            when(support.findNextDispatchFrames(eq("wide"), eq(8))).thenReturn(read);
            Dispatcher dispatcher = mock(Dispatcher.class);
            List<List<DispatchFrame>> slices = Collections.synchronizedList(new ArrayList<>());
            when(dispatcher.planHost(any(), anyInt(), anyLong(), anyList())).thenAnswer(inv -> {
                slices.add(new ArrayList<>(inv.<List<DispatchFrame>>getArgument(3)));
                return Arrays.asList(bookingOn("h"));
            });
            s.setHostManager(hosts);
            s.setDispatchSupport(support);
            s.setDispatcher(dispatcher);
            Map<String, List<String>> byHost =
                    (Map<String, List<String>>) (Map<?, ?>) map(s, "plannedByHost");
            byHost.put("host1", new ArrayList<>(Arrays.asList("wide")));
            byHost.put("host2", new ArrayList<>(Arrays.asList("wide")));
            Map<String, List<int[]>> bySlice =
                    (Map<String, List<int[]>>) (Map<?, ?>) map(s, "planSliceByHostLayer");
            bySlice.put("host1|wide", new ArrayList<>(Arrays.asList(new int[] {0, 5, 100})));
            bySlice.put("host2|wide", new ArrayList<>(Arrays.asList(new int[] {5, 3, 100})));
            ((Map<String, Integer>) (Map<?, ?>) map(s, "plannedFramesByLayer")).put("wide", 8);

            assertEquals(2, s.planBookings().size());
            verify(support, times(1)).findNextDispatchFrames(anyString(), anyInt());
            verify(support, times(1)).findNextDispatchFrames("wide", 8);
            assertEquals(2, slices.size());
            Set<DispatchFrame> seen = new HashSet<>();
            int total = 0;
            for (List<DispatchFrame> slice : slices) {
                total += slice.size();
                seen.addAll(slice);
            }
            assertEquals("the slices cover the read", 8, total);
            assertEquals("and never share a frame", 8, seen.size());
            List<DispatchFrame> first = slices.get(0).size() == 5 ? slices.get(0) : slices.get(1);
            assertEquals("the first slice is the head of the read", read.subList(0, 5), first);
        } finally {
            pool.shutdownNow();
        }
    }

    private static List<DispatchFrame> frames(int n) {
        List<DispatchFrame> out = new ArrayList<>();
        for (int i = 0; i < n; i++) {
            DispatchFrame f = new DispatchFrame();
            f.id = "f" + i;
            out.add(f);
        }
        return out;
    }

    @Test
    public void aSliceIsClippedToTheFramesTheReadReturned() {
        // The placements accounted for 8 frames (host1: 0-5, host2: 5-8) but the
        // layer had only 3 WAITING: the first host gets the 3, the second nothing,
        // and malformed offsets or counts never throw.
        List<DispatchFrame> read = frames(3);
        Maestro.PlannedLayer planned = new Maestro.PlannedLayer("short", read);
        assertEquals(read, planned.slice(0, 5));
        assertTrue("an offset past the end is an empty slice", planned.slice(5, 3).isEmpty());
        assertEquals("a slice inside the read is exact", read.subList(1, 3), planned.slice(1, 2));
        assertEquals(read, planned.slice(0, 3));
        assertTrue(planned.slice(3, 1).isEmpty());
        assertEquals("a negative offset reads from the head", read.subList(0, 2),
                planned.slice(-4, 2));
        assertTrue("a negative count is an empty slice", planned.slice(0, -1).isEmpty());
        assertTrue(planned.slice(-1, -1).isEmpty());
        assertTrue(
                new Maestro.PlannedLayer("empty", Collections.emptyList()).slice(0, 5).isEmpty());
    }


    @Test
    public void theGrantNeverExceedsTheLargestHost() {
        Maestro.LayerCandidate c = layer(CORE, GB, 0, 0);
        c.layerId = "big";
        c.threadable = true;
        c.layerMaxRssKb = 200 * GB;
        // 200G at 4G per core asks 50 cores; the largest host has 16.
        Maestro.sizeFromMemory(Arrays.asList(c), 4 * GB, 16 * CORE, new HashMap<>());
        assertEquals(16 * CORE, c.layerCoresMin);
        assertEquals(200 * GB, c.layerMemMin);
    }

    // ---- the folder ceiling against the database's own count -------------

    private static FrameBooking folderBooking(String jobId, int coresReserved) {
        VirtualProc p = new VirtualProc();
        p.hostId = "host";
        p.jobId = jobId;
        p.coresReserved = coresReserved;
        return new FrameBooking(new DispatchFrame(), p);
    }

    @Test
    public void theFolderTrimHoldsTheCapFromTheDatabasesCount() {
        // The folder's procs reserve 700 of an 800 cap (one core short), and the
        // layer was sized from its memory to 2 cores: a count built from
        // int_cores_min would have let the plan through, the real count trims it.
        Maestro s = new Maestro();
        Map<String, Integer> cap = Collections.singletonMap("f", 8 * CORE);
        Map<String, Integer> seed = Collections.singletonMap("f", 7 * CORE);
        Map<String, String> jobFolder = Collections.singletonMap("job", "f");
        List<FrameBooking> planned = Arrays.asList(folderBooking("job", 2 * CORE),
                folderBooking("job", 2 * CORE), folderBooking("job", CORE),
                folderBooking("job", CORE), folderBooking("other", 2 * CORE));
        List<FrameBooking> kept = s.trimOverFolderCeiling(planned, cap, seed, jobFolder);
        int folderTotal = seed.get("f");
        for (FrameBooking b : kept)
            if ("job".equals(b.proc.getJobId()))
                folderTotal += b.proc.coresReserved;
        assertEquals("exactly the one 1-core frame fits under the cap", 2, kept.size());
        assertEquals(8 * CORE, folderTotal);
        assertTrue("the uncapped folder's booking is untouched", kept.contains(planned.get(4)));
    }

    @Test
    public void aFolderAtItsCapWaitsOnLimit() {
        // A layer sized up from its memory to 2 cores, whose folder has 7 of 8
        // cores reserved: it must gate, and the waitlist must say "limit" even
        // though a free host could take it.
        Maestro s = new Maestro();
        Maestro.LayerCandidate c = grantLayer("sized", true, 100, 0, 4L * CueUtil.GB);
        c.layerMaxRssKb = 8L * CueUtil.GB;
        Maestro.sizeFromMemory(Arrays.asList(c), MPC, Integer.MAX_VALUE, new HashMap<>());
        assertEquals(2 * CORE, c.layerCoresMin);
        c.folderId = "f";
        c.folderMax = 8 * CORE;
        c.folderRunning = 7 * CORE;
        List<Maestro.BookableHost> hosts = Arrays.asList(freeHost(16 * CORE, 64 * GB, 0, 0));
        assertEquals("limit", s.waitlistReason(c, hosts, hosts, c.folderRunning, Integer.MAX_VALUE,
                null, new HashMap<>()));
        c.folderRunning = 6 * CORE;
        assertFalse("one core more of room and the folder no longer gates",
                "limit".equals(s.waitlistReason(c, hosts, hosts, c.folderRunning, Integer.MAX_VALUE,
                        null, new HashMap<>())));
    }

    // ---- the split of a failed chunk ---------------------------------------

    private static List<FrameBooking> bookingsOn(int perHost, String... hosts) {
        List<FrameBooking> out = new ArrayList<>();
        for (String h : hosts)
            for (int i = 0; i < perHost; i++)
                out.add(bookingOn(h));
        return out;
    }

    @Test
    public void theSplitFallsOnTheHostBoundaryNearestTheMiddle() {
        // 2 on a, 5 on b, 3 on c: boundaries at 2 and 7, the middle is 5.
        List<FrameBooking> piece = new ArrayList<>();
        piece.addAll(bookingsOn(2, "a"));
        piece.addAll(bookingsOn(5, "b"));
        piece.addAll(bookingsOn(3, "c"));
        assertEquals(7, Maestro.hostAlignedMid(piece));
        assertEquals("two hosts split between them", 1,
                Maestro.hostAlignedMid(bookingsOn(1, "a", "b")));
        assertEquals("one host never splits", -1, Maestro.hostAlignedMid(bookingsOn(5, "a")));
        assertEquals(-1, Maestro.hostAlignedMid(Collections.<FrameBooking>emptyList()));
    }

    /**
     * A Maestro whose commit is a fake: a piece that carries a booking on a bad host throws, the
     * way a trigger rejecting one frame fails the whole transaction; any other piece "commits".
     */
    private static final class SplittingMaestro extends Maestro {
        final Set<String> badHosts = new HashSet<>();
        final List<List<FrameBooking>> attempts = new ArrayList<>();
        final List<FrameBooking> committed = new ArrayList<>();

        SplittingMaestro() {
            // the lock release on demotion runs through the DAO, against the mocked connection
            setMaestroDao(new MaestroDaoJdbc(new MockEnvironment()));
        }

        @Override
        List<FrameBooking> commitPiece(List<FrameBooking> piece) {
            attempts.add(new ArrayList<>(piece));
            for (FrameBooking b : piece)
                if (badHosts.contains(b.proc.getHostId()))
                    throw new RuntimeException("Job exceeded max folder resources");
            committed.addAll(piece);
            return new ArrayList<>(piece);
        }

        @Override
        void launchPiece(List<FrameBooking> won) {
            // no launch pool in a bare Maestro; the commit is what these tests watch
        }
    }

    private static SplittingMaestro splitter(int budgetTx, String... badHosts) throws Exception {
        Connection held = mock(Connection.class);
        when(held.isValid(anyInt())).thenReturn(true);
        SplittingMaestro s = new SplittingMaestro();
        set(s, "leaderConn", held);
        set(s, "commitSplitMaxTx", budgetTx);
        s.badHosts.addAll(Arrays.asList(badHosts));
        return s;
    }

    private static Set<String> hostsOf(List<FrameBooking> bookings) {
        Set<String> out = new HashSet<>();
        for (FrameBooking b : bookings)
            out.add(b.proc.getHostId());
        return out;
    }

    private static final String[] EIGHT_HOSTS = {"a", "b", "c", "d", "e", "f", "g", "h"};

    @Test
    public void oneBadHostCostsOnlyItsOwnBookings() throws Exception {
        SplittingMaestro s = splitter(64, "e");
        List<FrameBooking> planned = bookingsOn(3, EIGHT_HOSTS);
        List<FrameBooking> won = s.commitInChunks(planned);
        assertEquals("every other host's bookings landed this tick", 21, won.size());
        assertFalse(hostsOf(won).contains("e"));
        assertEquals(7, hostsOf(won).size());
        assertEquals(3, s.lastCommitDropped);
        // The bad host sits in one half at every level: one failed attempt per
        // level plus the sibling that commits, log2(8) = 3 levels.
        assertEquals(3, s.lastCommitSplits);
        assertTrue("retry transactions <= 2 * ceil(log2 hosts)", 2 * s.lastCommitSplits <= 6);
        assertEquals(7, s.attempts.size());
    }

    @Test
    public void twoBadHostsCostExactlyTheirBookings() throws Exception {
        SplittingMaestro s = splitter(64, "b", "g");
        List<FrameBooking> won = s.commitInChunks(bookingsOn(3, EIGHT_HOSTS));
        assertEquals(18, won.size());
        assertFalse(hostsOf(won).contains("b"));
        assertFalse(hostsOf(won).contains("g"));
        assertEquals(6, s.lastCommitDropped);
        assertTrue("two bad hosts, each within 2 * ceil(log2 hosts) retries",
                2 * s.lastCommitSplits <= 2 * 6);
    }

    @Test
    public void whenEveryHostIsBadTheBudgetBoundsTheTick() throws Exception {
        // Four retry transactions: two splits, then the remaining pieces drop
        // whole, which is the old whole-chunk behaviour.
        SplittingMaestro s = splitter(4, EIGHT_HOSTS);
        List<FrameBooking> won = s.commitInChunks(bookingsOn(3, EIGHT_HOSTS));
        assertTrue(won.isEmpty());
        assertEquals(24, s.lastCommitDropped);
        assertEquals(2, s.lastCommitSplits);
        // The chunk, its two halves, and the two quarters of the first half.
        assertEquals(5, s.attempts.size());
    }

    @Test
    public void aSingleHostPieceIsNeverSplit() throws Exception {
        SplittingMaestro s = splitter(64, "a");
        List<FrameBooking> won = s.commitInChunks(bookingsOn(5, "a"));
        assertTrue(won.isEmpty());
        assertEquals(1, s.attempts.size());
        assertEquals(0, s.lastCommitSplits);
        assertEquals(5, s.lastCommitDropped);
    }

    @Test
    public void aHealthyTickSpendsNoBudget() throws Exception {
        SplittingMaestro s = splitter(64);
        List<FrameBooking> planned = bookingsOn(3, EIGHT_HOSTS);
        assertEquals(planned.size(), s.commitInChunks(planned).size());
        assertEquals(1, s.attempts.size());
        assertEquals(0, s.lastCommitSplits);
        assertEquals(0, s.lastCommitDropped);
    }

    @Test
    public void lostLeadershipMidSplitStopsRetrying() throws Exception {
        // The lock connection closes after the first probe (the one before the
        // chunk): the failed chunk is dropped whole rather than retried without
        // the lock, and no split is counted.
        Connection conn = mock(Connection.class);
        when(conn.isClosed()).thenReturn(false, true);
        when(conn.isValid(anyInt())).thenReturn(true, false);
        when(conn.prepareStatement(anyString())).thenReturn(mock(PreparedStatement.class));
        SplittingMaestro s = new SplittingMaestro();
        set(s, "leaderConn", conn);
        set(s, "commitSplitMaxTx", 64);
        s.badHosts.add("c");
        List<FrameBooking> won = s.commitInChunks(bookingsOn(3, "a", "b", "c", "d"));
        assertTrue(won.isEmpty());
        assertEquals(1, s.attempts.size());
        assertEquals(0, s.lastCommitSplits);
        assertEquals(12, s.lastCommitDropped);
    }

    @Test
    public void aFailedPieceLeavesNoDeltasForItsRetry() throws Exception {
        // The flush of the failed attempt left deltas in the buffers; the halves
        // must credit only their own procs.
        SplittingMaestro s = splitter(64, "b");
        String[] buffers = {"subDeltas", "layerDeltas", "jobDeltas"};
        for (String b : buffers)
            deltas(s, b).put("left by the failed flush", new long[] {1, 2});
        s.commitInChunks(bookingsOn(2, "a", "b"));
        for (String b : buffers)
            assertTrue(b + " must not reach the retry", deltas(s, b).isEmpty());
    }

    @Test
    public void theDropNamesTheStatementThatRaised() {
        // The DAO wraps Spring's translation of a JDBC batch failure, whose
        // chained SQLException carries the trigger's message.
        java.sql.BatchUpdateException batch =
                new java.sql.BatchUpdateException("Batch entry 2 failed", new int[0]);
        batch.setNextException(new java.sql.SQLException(
                "ERROR: Job exceeded max folder resources\n  Where: PL/pgSQL function"));
        RuntimeException wrapped = new FrameReservationException("reservation failed",
                new org.springframework.jdbc.UncategorizedSQLException("batch", "UPDATE", batch));
        String msg = Maestro.rootCauseMessage(wrapped);
        assertTrue(msg, msg.contains("Job exceeded max folder resources"));
        assertEquals("RuntimeException: plain",
                Maestro.rootCauseMessage(new RuntimeException("plain")));
    }

    // ---- reservation width gate -------------------------------------------

    /** A host of {@code cores} whole cores and {@code memGb} GB running {@code procs} procs. */
    private static Maestro.BookableHost gateHost(String id, int cores, long memGb, int procs,
            int busyCores, long busyMemGb) {
        Maestro.BookableHost h = host("alloc", "tags", "Linux", (cores - busyCores) * CORE,
                (memGb - busyMemGb) * GB, 0, 0, cores * CORE, memGb * GB, 0, 0);
        h.hostId = id;
        h.hostName = id;
        h.runningProcs = procs;
        return h;
    }

    /** A host saturated by {@code procs} frames of {@code procCores} cores each. */
    private static Maestro.BookableHost fullHost(String id, int cores, long memGb, int procCores) {
        int procs = cores / procCores;
        return gateHost(id, cores, memGb, procs, cores, memGb / 2);
    }

    private static Maestro.LayerCandidate gateLayer(String id, int cores, long memGb, int waiting) {
        Maestro.LayerCandidate c = layer(cores * CORE, memGb * GB, 0, 0);
        c.layerId = id;
        c.jobId = "job-" + id;
        c.waitingFrameCount = waiting;
        c.folderMax = -1;
        c.rssProven = true;
        return c;
    }

    @Test
    public void memPerCoreIsTheGroupsMemoryOverItsCores() {
        // 32 cores / 128G and 256 cores / 1T are both 4G per core.
        assertEquals(4 * GB,
                Maestro.memPerWholeCoreKb(Arrays.asList(freeHost(32 * CORE, 128 * GB, 0, 0),
                        freeHost(256 * CORE, 1024 * GB, 0, 0))));
        // Mixed shapes: 320G over 32 cores.
        assertEquals(10 * GB, Maestro.memPerWholeCoreKb(Arrays
                .asList(freeHost(16 * CORE, 64 * GB, 0, 0), freeHost(16 * CORE, 256 * GB, 0, 0))));
    }

    @Test
    public void widthIsTheWiderOfCoresAndMemoryInCoreEquivalents() {
        double perCore = 4 * GB;
        assertEquals("cores-bound", 48.0, Maestro.width(gateLayer("a", 48, 8, 1), perCore), 1e-9);
        assertEquals("memory-bound", 16.0, Maestro.width(gateLayer("a", 1, 64, 1), perCore), 1e-9);
        Maestro.LayerCandidate small = gateLayer("a", 1, 0, 1);
        small.layerMemMin = 128 * 1024; // 128M
        assertEquals("a small frame is one core wide", 1.0, Maestro.width(small, perCore), 1e-9);
        assertEquals("no memory figure counts cores only", 1.0,
                Maestro.width(gateLayer("a", 1, 64, 1), 0), 1e-9);
    }

    @Test
    public void occupantWidthCountsOnlyHostsTheLayerFits() {
        double perCore = 4 * GB;
        Maestro.LayerCandidate wide = gateLayer("wide", 48, 8, 1);
        List<Maestro.BookableHost> hosts = Arrays.asList(
                // Too small for 48 cores: its 32 one-core procs are skipped.
                fullHost("small", 32, 128, 1),
                // Fits: 4 procs of 48 cores.
                fullHost("big", 192, 768, 48),
                // Fits, but runs nothing.
                gateHost("empty", 256, 1024, 0, 0, 0));
        assertEquals(48.0, Maestro.occupantWidth(wide, hosts, perCore), 1e-9);
        assertNull("no procs on any fitting host", Maestro.occupantWidth(wide,
                Arrays.asList(fullHost("small", 32, 128, 1), gateHost("empty", 256, 1024, 0, 0, 0)),
                perCore));
    }

    @Test
    public void occupantWidthSeesMemoryBoundOccupants() {
        // Two 1-core frames using 64G each: 128G over 4G per core is 32 cores, 16 a proc.
        Maestro.BookableHost h = gateHost("h", 64, 256, 2, 2, 128);
        assertEquals(16.0, Maestro.occupantWidth(gateLayer("a", 1, 1, 1), Arrays.asList(h), 4 * GB),
                1e-9);
    }

    @Test
    public void occupantWidthHonoursPins() {
        Maestro.LayerCandidate pinned = gateLayer("p", 4, 4, 1);
        pinned.pinnedIds = new HashSet<>(Arrays.asList("mine"));
        List<Maestro.BookableHost> hosts =
                Arrays.asList(fullHost("mine", 32, 128, 8), fullHost("other", 32, 128, 1));
        assertEquals(8.0, Maestro.occupantWidth(pinned, hosts, 4 * GB), 1e-9);
    }

    @Test
    public void occupiedHostsFreezesOnlyHostsWithProcs() {
        Maestro.BookableHost busy = fullHost("busy", 32, 128, 1);
        List<Maestro.BookableHost> frozen =
                Maestro.occupiedHosts(Arrays.asList(busy, gateHost("empty", 32, 128, 0, 0, 0)));
        assertEquals(1, frozen.size());
        busy.coresIdle = 16 * CORE; // a placement later this tick
        assertEquals("the snapshot keeps the pre-placement idle", 0, frozen.get(0).coresIdle);
    }

    private static Double streamOf(List<Maestro.LayerCandidate> group, Maestro.LayerCandidate self,
            double perCore) {
        return Maestro.streamWidth(Maestro.streamSnapshot(group, perCore), self.layerId);
    }

    @Test
    public void streamWidthIsTheWaitingWeightedMedian() {
        double perCore = 4 * GB;
        Maestro.LayerCandidate self = gateLayer("self", 48, 8, 1);
        Maestro.LayerCandidate ones = gateLayer("ones", 1, 1, 100);
        Maestro.LayerCandidate eights = gateLayer("eights", 8, 8, 10);
        List<Maestro.LayerCandidate> group = Arrays.asList(self, ones, eights);
        assertEquals(1.0, streamOf(group, self, perCore), 1e-9);
        eights.waitingFrameCount = 1000;
        assertEquals("the larger backlog sets the stream", 8.0, streamOf(group, self, perCore),
                1e-9);
    }

    @Test
    public void streamWidthLeavesOutTheJudgedLayer() {
        Maestro.LayerCandidate self = gateLayer("self", 48, 8, 1_000_000);
        Maestro.LayerCandidate ones = gateLayer("ones", 1, 1, 10);
        assertEquals(1.0, streamOf(Arrays.asList(self, ones), self, 4 * GB), 1e-9);
    }

    @Test
    public void streamWidthIsUndefinedWithNoOtherWaitingCandidate() {
        Maestro.LayerCandidate self = gateLayer("self", 48, 8, 10);
        Maestro.LayerCandidate drained = gateLayer("drained", 1, 1, 0);
        assertNull(streamOf(Arrays.asList(self, drained), self, 4 * GB));
        assertNull(streamOf(Collections.singletonList(self), self, 4 * GB));
    }

    @Test
    public void wideEnoughFollowsTheBehaviourTable() {
        double r = 4.0;
        assertTrue("48 vs 1-core stream", Maestro.wideEnough(48, 1.0, 1.0, r));
        assertTrue("24 vs 1-core stream", Maestro.wideEnough(24, 1.0, 1.0, r));
        assertTrue("48 vs 8-core stream on 256-core hosts", Maestro.wideEnough(48, 8.0, 8.0, r));
        assertTrue("1-core 64G vs 4G stream", Maestro.wideEnough(16, 1.0, null, r));
        assertFalse("1-core 1G vs 128M stream", Maestro.wideEnough(1, 1.0 / 32, null, r));
        assertFalse("32 vs 32", Maestro.wideEnough(32, 32.0, 32.0, r));
        assertTrue("exactly at the ratio", Maestro.wideEnough(4, 1.0, 1.0, r));
    }

    @Test
    public void wideEnoughFloorsTheCompetitorAtOneCore() {
        for (int cores = 1; cores <= 3; cores++)
            assertFalse(cores + " cores", Maestro.wideEnough(cores, 0.1, 0.1, 4.0));
        assertTrue(Maestro.wideEnough(4, 0.1, 0.1, 4.0));
    }

    @Test
    public void wideEnoughUsesTheSmallerDefinedCompetitor() {
        assertFalse("no competitor", Maestro.wideEnough(1000, null, null, 4.0));
        assertTrue("stream only", Maestro.wideEnough(8, 2.0, null, 4.0));
        assertTrue("occupants only", Maestro.wideEnough(8, null, 2.0, 4.0));
        assertTrue("the smaller wins", Maestro.wideEnough(8, 2.0, 48.0, 4.0));
        assertTrue("the smaller wins", Maestro.wideEnough(8, 48.0, 2.0, 4.0));
    }

    @Test
    public void debtAccruesOnlyForReasonsAReservationFixes() {
        assertTrue(Maestro.debtAccrues("capacity"));
        assertTrue(Maestro.debtAccrues("no fit"));
        assertTrue(Maestro.debtAccrues("held"));
        assertFalse(Maestro.debtAccrues("share"));
        assertFalse(Maestro.debtAccrues("no license"));
        assertFalse(Maestro.debtAccrues("limit"));
        assertFalse(Maestro.debtAccrues("flowing"));
        assertFalse(Maestro.debtAccrues(null));
    }

    @Test
    public void theWidthRatioDefaultsToFourAndNeverDropsBelowOne() {
        assertEquals(4.0, Maestro.reservationWidthRatio(new MockEnvironment()), 0);
        assertEquals(6.0,
                Maestro.reservationWidthRatio(
                        new MockEnvironment().withProperty("maestro.reservation_width_ratio", "6")),
                0);
        assertEquals(1.0, Maestro.reservationWidthRatio(
                new MockEnvironment().withProperty("maestro.reservation_width_ratio", "0.5")), 0);
    }

    // ---- reservation width gate: one group's tick -------------------------

    /** Ticks one group through dispatchGroupWithScoring and keeps the reservation requests. */
    private static final class GateTick {
        final Maestro s = new Maestro();
        final List<Maestro.ReservationRequest> reqs = new ArrayList<>();
        final Map<String, Maestro.LimitBudget> limitBudgets = new HashMap<>();
        final Map<String, Set<String>> limitSeats = new HashMap<>();

        GateTick() throws Exception {
            set(s, "env", new MockEnvironment());
            set(s, "lastTickStats", new MaestroMetrics.TickStats());
        }

        /** Give the layer a debt that crosses the 5-minute threshold on this tick. */
        GateTick pastThreshold(String layerId) throws Exception {
            map(s, "blockedDebtMs").put(layerId, 300_000L);
            map(s, "lastSeenMs").put(layerId, System.currentTimeMillis() - 1000);
            return this;
        }

        long debt(String layerId) throws Exception {
            return (Long) map(s, "blockedDebtMs").get(layerId);
        }

        boolean requested(String layerId) {
            return reqs.stream().anyMatch(r -> r.candidate.layerId.equals(layerId));
        }

        /** One tick of the group: idle hosts are those with any idle core. */
        void run(List<Maestro.BookableHost> fullHosts, Maestro.LayerCandidate... layers) {
            List<Maestro.BookableHost> idle = new ArrayList<>();
            for (Maestro.BookableHost h : fullHosts)
                if (h.coresIdle >= CORE)
                    idle.add(h);
            s.dispatchGroupWithScoring(idle, fullHosts, new ArrayList<>(Arrays.asList(layers)),
                    new HashSet<>(), "alloc", new HashMap<>(), new HashMap<>(), new HashMap<>(),
                    reqs, new HashMap<>(), new HashMap<>(), limitBudgets, new HashMap<>(),
                    limitSeats);
        }
    }

    /** 20 x 32-core and 4 x 256-core hosts at 4G per core, saturated by 1-core frames. */
    private static List<Maestro.BookableHost> mixedFarm() {
        List<Maestro.BookableHost> hosts = new ArrayList<>();
        for (int i = 0; i < 20; i++)
            hosts.add(fullHost("small" + i, 32, 128, 1));
        for (int i = 0; i < 4; i++)
            hosts.add(fullHost("big" + i, 256, 1024, 1));
        return hosts;
    }

    @Test
    public void aWideLayerOnAMixedFarmReservesOnceItsDebtCrosses() throws Exception {
        GateTick tick = new GateTick().pastThreshold("wide");
        List<Maestro.BookableHost> farm = mixedFarm();
        tick.run(farm, gateLayer("stream", 1, 4, 10_000), gateLayer("wide", 48, 8, 10));
        assertTrue("the 48-core layer requests", tick.requested("wide"));
        assertFalse("the stream never does", tick.requested("stream"));

        tick.s.grantReservations(tick.reqs);
        Map<String, Object> reservations = map(tick.s, "reservations");
        assertFalse("it is granted hosts", reservations.isEmpty());
        for (Map.Entry<String, Object> e : reservations.entrySet()) {
            assertTrue("only a host that fits 48 cores", e.getKey().startsWith("big"));
            assertEquals("wide", ((Maestro.Reservation) e.getValue()).layerId);
        }
    }

    @Test
    public void narrowLayersNeverRequestEvenPastTheThreshold() throws Exception {
        GateTick tick = new GateTick().pastThreshold("one").pastThreshold("two");
        tick.run(mixedFarm(), gateLayer("one", 1, 4, 10_000), gateLayer("two", 2, 8, 10_000));
        assertTrue("no requests: " + tick.reqs.size(), tick.reqs.isEmpty());
        assertTrue("they still carry debt", tick.debt("one") > 300_000L);
    }

    @Test
    public void aWideLayerWithTheLargestBacklogStillQualifies() throws Exception {
        // The fitting hosts run the wide layer's own 48-core frames, so only the
        // stream keeps it wide; were its own backlog counted, the stream would be 48.
        List<Maestro.BookableHost> farm = new ArrayList<>();
        for (int i = 0; i < 4; i++)
            farm.add(fullHost("big" + i, 192, 768, 48));
        GateTick tick = new GateTick().pastThreshold("wide");
        tick.run(farm, gateLayer("stream", 1, 4, 100), gateLayer("wide", 48, 8, 1_000_000));
        assertTrue(tick.requested("wide"));
    }

    @Test
    public void aSeatHeldWideLayerAccruesNoDebtAndMakesNoRequest() throws Exception {
        List<Maestro.BookableHost> farm = mixedFarm();
        // One free host fits it, but the HOST limit's only seat is taken elsewhere.
        farm.add(gateHost("free", 256, 1024, 0, 0, 0));
        Maestro.LayerCandidate wide = gateLayer("wide", 48, 8, 10);
        wide.limitIds = Collections.singletonList("lic");
        GateTick tick = new GateTick();
        tick.limitBudgets.put("lic", new Maestro.LimitBudget("lic", "lic", true, 0, 1,
                new HashSet<>(Collections.singletonList("elsewhere"))));
        map(tick.s, "lastSeenMs").put("wide", System.currentTimeMillis() - 1000);
        tick.run(farm, wide);
        assertEquals("no debt while seat-held", 0L, tick.debt("wide"));
        assertFalse(tick.requested("wide"));
    }

    @Test
    public void aSeatHeldLayerSpendsTheDebtItHad() throws Exception {
        List<Maestro.BookableHost> farm = mixedFarm();
        farm.add(gateHost("free", 256, 1024, 0, 0, 0));
        Maestro.LayerCandidate wide = gateLayer("wide", 48, 8, 10);
        wide.limitIds = Collections.singletonList("lic");
        GateTick tick = new GateTick().pastThreshold("wide");
        tick.limitBudgets.put("lic", new Maestro.LimitBudget("lic", "lic", true, 0, 1,
                new HashSet<>(Collections.singletonList("elsewhere"))));
        tick.run(farm, wide);
        assertTrue("debt decays", tick.debt("wide") < 300_000L);
        assertFalse(tick.requested("wide"));
    }

    @Test
    public void aLayerHoldingReservationsKeepsRequestingPastTheGate() throws Exception {
        // Its own 48-core frames now fill the hosts and nothing else waits, so
        // the gate alone would turn it away.
        List<Maestro.BookableHost> farm = new ArrayList<>();
        for (int i = 0; i < 4; i++)
            farm.add(fullHost("big" + i, 192, 768, 48));
        Maestro.LayerCandidate wide = gateLayer("wide", 48, 8, 10);
        assertFalse(Maestro.wideEnough(Maestro.width(wide, 4 * GB), null,
                Maestro.occupantWidth(wide, farm, 4 * GB), 4.0));
        GateTick tick = new GateTick();
        map(tick.s, "reservations").put("big0", new Maestro.Reservation("wide", 100, 48 * CORE));
        tick.run(farm, wide);
        assertTrue(tick.requested("wide"));
    }

    @Test
    public void theStreamIsTakenBeforePlacement() throws Exception {
        // Two 32-core hosts each run three 8-core frames and have 8 cores idle. The
        // one-core stream books all 16 of its frames this tick; it must still count
        // as the 16-core layer's competitor, or only the 8-core occupants would.
        List<Maestro.BookableHost> farm =
                Arrays.asList(gateHost("a", 32, 128, 3, 24, 32), gateHost("b", 32, 128, 3, 24, 32));
        Maestro.LayerCandidate ones = gateLayer("ones", 1, 1, 16);
        GateTick tick = new GateTick().pastThreshold("wide");
        tick.run(farm, ones, gateLayer("wide", 16, 8, 10));
        assertEquals("the stream placed every frame", 0, ones.waitingFrameCount);
        assertTrue(tick.requested("wide"));
    }

    /** A HOST limit whose seats are all taken, by {@code holders}. */
    private static Maestro.LimitBudget fullSeats(String... holders) {
        return new Maestro.LimitBudget("lic", "lic", true, 0, holders.length,
                new HashSet<>(Arrays.asList(holders)));
    }

    private static Maestro.LayerCandidate seatLayer() {
        Maestro.LayerCandidate wide = gateLayer("wide", 48, 8, 10);
        wide.limitIds = Collections.singletonList("lic");
        return wide;
    }

    @Test
    public void aWideLayerWithNoSeatOnAnyBusyHostIsNoLicense() throws Exception {
        GateTick tick = new GateTick().pastThreshold("wide");
        tick.limitBudgets.put("lic", fullSeats("elsewhere"));
        tick.run(mixedFarm(), seatLayer());
        assertEquals("no license", map(tick.s, "waitReasonByLayer").get("wide"));
        assertTrue("debt decays", tick.debt("wide") < 300_000L);
        assertFalse(tick.requested("wide"));
    }

    @Test
    public void aSeatHeldByABusyFittingHostStillQualifies() throws Exception {
        GateTick tick = new GateTick().pastThreshold("wide");
        tick.limitBudgets.put("lic", fullSeats("big0", "big1"));
        tick.run(mixedFarm(), seatLayer());
        assertEquals("capacity", map(tick.s, "waitReasonByLayer").get("wide"));
        assertTrue(tick.requested("wide"));
    }

    @Test
    public void anIdleSeatlessHostDoesNotMaskABusySeatedOne() throws Exception {
        // "free" fits the layer right now but can't give it a seat; busy big0 holds the seat
        // and frees for it once drained, so the layer is waiting on capacity, not a license.
        List<Maestro.BookableHost> farm = mixedFarm();
        farm.add(gateHost("free", 256, 1024, 0, 0, 0));
        GateTick tick = new GateTick().pastThreshold("wide");
        tick.limitBudgets.put("lic", fullSeats("big0"));
        tick.run(farm, seatLayer());
        assertEquals("capacity", map(tick.s, "waitReasonByLayer").get("wide"));
        assertTrue("debt accrues", tick.debt("wide") > 300_000L);
        assertTrue(tick.requested("wide"));
        for (Maestro.BookableHost h : tick.reqs.get(0).targetHosts())
            assertEquals("only the seated host is offered", "big0", h.hostId);

        // The cap counts every fitting host (floor(0.5 * 5) = 2), not just the one seated
        // host (floor(0.5 * 1) = 0), so the seated host is reserved.
        tick.s.grantReservations(tick.reqs);
        Map<String, Object> reservations = map(tick.s, "reservations");
        assertEquals(Collections.singleton("big0"), reservations.keySet());
    }

    @Test
    public void reservationTargetsSkipHostsWithoutASeat() throws Exception {
        GateTick tick = new GateTick().pastThreshold("wide");
        tick.limitBudgets.put("lic", fullSeats("big0", "big1"));
        tick.run(mixedFarm(), seatLayer());
        Set<String> offered = new HashSet<>();
        for (Maestro.BookableHost h : tick.reqs.get(0).targetHosts())
            offered.add(h.hostId);
        assertEquals(new HashSet<>(Arrays.asList("big0", "big1")), offered);

        tick.s.grantReservations(tick.reqs);
        Map<String, Object> reservations = map(tick.s, "reservations");
        assertFalse(reservations.isEmpty());
        for (String hostId : reservations.keySet())
            assertTrue(hostId, offered.contains(hostId));
    }

    @Test
    public void aSeatTakenByALaterGroupIsNotReserved() throws Exception {
        // The pool's one seat is free when the wide layer's group plans, so every big host is
        // a target. A later group then takes that seat on its own idle host; grants run after
        // all groups and must see the seat gone, or the wide layer would hold a host it can't use.
        GateTick tick = new GateTick().pastThreshold("wide");
        tick.limitBudgets.put("lic",
                new Maestro.LimitBudget("lic", "lic", true, 0, 1, new HashSet<>()));
        tick.run(mixedFarm(), seatLayer());
        assertTrue(tick.requested("wide"));
        assertEquals(4, tick.reqs.get(0).targetHosts().size());

        Maestro.LayerCandidate narrow = gateLayer("narrow", 1, 4, 1);
        narrow.limitIds = Collections.singletonList("lic");
        tick.run(Collections.singletonList(gateHost("other", 32, 128, 0, 0, 0)), narrow);
        assertEquals("the later group took the seat", 0, narrow.waitingFrameCount);

        assertTrue(tick.reqs.get(0).targetHosts().isEmpty());
        tick.s.grantReservations(tick.reqs);
        assertTrue(map(tick.s, "reservations").isEmpty());
    }

}
