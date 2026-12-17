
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

package com.imageworks.spcue.test.dao.postgres;

import java.io.File;
import java.sql.Timestamp;
import java.util.Arrays;
import java.util.Collections;
import java.util.List;
import java.util.Map;
import javax.annotation.Resource;

import com.google.common.collect.ImmutableList;
import org.junit.Rule;
import org.junit.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.core.env.Environment;
import org.springframework.core.env.MapPropertySource;
import org.springframework.core.env.StandardEnvironment;
import org.springframework.test.annotation.Rollback;
import org.springframework.test.context.ContextConfiguration;
import org.springframework.test.context.junit4.AbstractTransactionalJUnit4SpringContextTests;
import org.springframework.test.context.support.AnnotationConfigContextLoader;
import org.springframework.test.context.transaction.AfterTransaction;
import org.springframework.test.context.transaction.BeforeTransaction;
import org.springframework.transaction.annotation.Transactional;

import com.imageworks.spcue.DispatchFrame;
import com.imageworks.spcue.DispatchHost;
import com.imageworks.spcue.FrameDetail;
import com.imageworks.spcue.FrameInterface;
import com.imageworks.spcue.JobDetail;
import com.imageworks.spcue.LayerInterface;
import com.imageworks.spcue.VirtualProc;
import com.imageworks.spcue.config.TestAppConfig;
import com.imageworks.spcue.dao.FrameDao;
import com.imageworks.spcue.dao.HostDao;
import com.imageworks.spcue.dao.MaestroDao;
import com.imageworks.spcue.dao.ProcDao;
import com.imageworks.spcue.dao.criteria.FrameSearchFactory;
import com.imageworks.spcue.dao.criteria.FrameSearchInterface;
import com.imageworks.spcue.dao.postgres.FrameDaoJdbc;
import com.imageworks.spcue.depend.FrameOnFrame;
import com.imageworks.spcue.dispatcher.DispatchSupport;
import com.imageworks.spcue.dispatcher.Dispatcher;
import com.imageworks.spcue.dispatcher.FrameBooking;
import com.imageworks.spcue.dispatcher.FrameReservationException;
import com.imageworks.spcue.dispatcher.QueuedFrameCompletion;
import com.imageworks.spcue.grpc.host.HardwareState;
import com.imageworks.spcue.grpc.job.CheckpointState;
import com.imageworks.spcue.grpc.job.FrameSearchCriteria;
import com.imageworks.spcue.grpc.job.FrameState;
import com.imageworks.spcue.grpc.job.FrameStateDisplayOverride;
import com.imageworks.spcue.grpc.job.FrameStateDisplayOverrideSeq;
import com.imageworks.spcue.grpc.report.FrameCompleteReport;
import com.imageworks.spcue.grpc.report.RenderHost;
import com.imageworks.spcue.grpc.report.RunningFrameInfo;
import com.imageworks.spcue.service.DependManager;
import com.imageworks.spcue.service.HostManager;
import com.imageworks.spcue.service.JobLauncher;
import com.imageworks.spcue.service.JobManager;
import com.imageworks.spcue.test.AssumingPostgresEngine;
import com.imageworks.spcue.util.CueUtil;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;

@Transactional
@ContextConfiguration(classes = TestAppConfig.class, loader = AnnotationConfigContextLoader.class)
public class FrameDaoTests extends AbstractTransactionalJUnit4SpringContextTests {

    @Autowired
    @Rule
    public AssumingPostgresEngine assumingPostgresEngine;

    @Resource
    FrameDao frameDao;

    @Resource
    JobManager jobManager;

    @Resource
    JobLauncher jobLauncher;

    @Resource
    HostDao hostDao;

    @Resource
    ProcDao procDao;

    @Resource
    HostManager hostManager;

    @Resource
    DependManager dependManager;

    @Resource
    DispatchSupport dispatchSupport;

    @Resource
    FrameSearchFactory frameSearchFactory;

    @Resource
    MaestroDao maestroDao;

    private static final String HOST = "beta";

    public DispatchHost createHost() {
        return hostDao.findDispatchHost(HOST);
    }

    @BeforeTransaction
    public void create() {

        RenderHost host = RenderHost.newBuilder().setName(HOST).setBootTime(1192369572)
                // The minimum amount of free space in the temporary directory to book a host.
                .setFreeMcp(CueUtil.GB).setFreeMem(53500).setFreeSwap(20760).setLoad(1)
                .setTotalMcp(CueUtil.GB4).setTotalMem(8173264).setTotalSwap(20960)
                .setNimbyEnabled(false).setNumProcs(1).setCoresPerProc(100)
                .addAllTags(ImmutableList.of("mcore", "4core", "8g")).setState(HardwareState.UP)
                .setFacility("spi").setFreeGpuMem((int) CueUtil.MB512)
                .setTotalGpuMem((int) CueUtil.MB512).build();

        hostManager.createHost(host);
    }

    @AfterTransaction
    public void destroy() {
        jdbcTemplate.update("DELETE FROM host WHERE str_name=?", HOST);
    }

    public JobDetail launchJob() {
        jobLauncher.testMode = true;
        jobLauncher.launch(new File("src/test/resources/conf/jobspec/jobspec.xml"));
        return jobManager.findJobDetail("pipe-dev.cue-testuser_shell_v1");
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testGetFrameDetail() {
        JobDetail job = launchJob();
        FrameInterface f = frameDao.findFrame(job, "0001-pass_1");
        FrameDetail frame = frameDao.getFrameDetail(f);
        frame = frameDao.getFrameDetail(f.getFrameId());
        assertEquals("0001-pass_1", frame.name);
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testFindFrameDetail() {
        JobDetail job = launchJob();
        FrameDetail frame = frameDao.findFrameDetail(job, "0001-pass_1");
        assertEquals("0001-pass_1", frame.name);
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testGetFrame() {
        JobDetail job = launchJob();
        FrameInterface f = frameDao.findFrame(job, "0001-pass_1");
        FrameInterface frame = frameDao.getFrame(f.getFrameId());
        assertEquals("0001-pass_1", frame.getName());
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testGetFrameByLayer() {
        JobDetail job = launchJob();
        FrameInterface f = frameDao.findFrame(job, "0001-pass_1");
        FrameInterface f2 = frameDao.findFrame((LayerInterface) f, 1);

        assertEquals(f.getFrameId(), f2.getFrameId());
        assertEquals(f.getLayerId(), f2.getLayerId());
        assertEquals(f.getJobId(), f2.getJobId());
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testFindFrame() {
        JobDetail job = launchJob();
        FrameInterface f = frameDao.findFrame(job, "0001-pass_1");
        assertEquals(f.getName(), "0001-pass_1");
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testFindFrames() {
        JobDetail job = launchJob();
        FrameSearchInterface r = frameSearchFactory.create(job);
        FrameSearchCriteria criteria = r.getCriteria();
        r.setCriteria(criteria.toBuilder().addFrames("0001-pass_1").build());
        assertEquals(1, frameDao.findFrames(r).size());
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testFindFrameDetails() {
        JobDetail job = launchJob();
        FrameSearchInterface r = frameSearchFactory.create(job);
        FrameSearchCriteria criteria = r.getCriteria();
        r.setCriteria(criteria.toBuilder().addFrames("0001-pass_1").build());
        assertEquals(1, frameDao.findFrameDetails(r).size());
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testgetOrphanedFrames() {
        assertEquals(0, frameDao.getOrphanedFrames(100).size());

        JobDetail job = launchJob();
        FrameInterface f = frameDao.findFrame(job, "0001-pass_1");

        /*
         * Update the first frame to the orphan state, which is a frame that is in the running
         * state, has no corresponding proc entry and has not been updated in the last 5 min. Set a
         * last-known host so getOrphanedFrames can surface it via lastResource.
         */
        jdbcTemplate.update("UPDATE frame SET str_state = 'RUNNING', "
                + "str_host = 'testhost', int_cores = 100, int_gpus = 0, "
                + "ts_updated = current_timestamp - interval '301' second WHERE pk_frame = ?",
                f.getFrameId());

        List<FrameDetail> orphans = frameDao.getOrphanedFrames(100);
        assertEquals(1, orphans.size());
        // lastResource is "host/cores/gpus"; the reaper parses the host from it without a second
        // lookup.
        assertEquals("testhost/100/0", orphans.get(0).lastResource);
        assertTrue(frameDao.isOrphan(f));

    }

    @Test
    @Transactional
    @Rollback(true)
    public void testUpdateFrameState() {
        JobDetail job = launchJob();
        FrameInterface f = frameDao.findFrame(job, "0001-pass_1");
        assertTrue(frameDao.updateFrameState(f, FrameState.RUNNING));

        assertEquals(FrameState.RUNNING.toString(), jdbcTemplate.queryForObject(
                "SELECT str_state FROM frame WHERE pk_frame=?", String.class, f.getFrameId()));
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testUpdateFrameStateWaitingKeepsTsUpdated() {
        JobDetail job = launchJob();
        FrameInterface f = frameDao.findFrame(job, "0001-pass_1_preprocess");
        jdbcTemplate.update("UPDATE frame SET ts_updated = timestamp '2000-01-01 00:00:00' "
                + "WHERE pk_frame=?", f.getFrameId());
        String tsQuery = "SELECT ts_updated FROM frame WHERE pk_frame=?";
        Timestamp waitingSince =
                jdbcTemplate.queryForObject(tsQuery, Timestamp.class, f.getFrameId());

        assertTrue(
                frameDao.updateFrameState(frameDao.getFrame(f.getFrameId()), FrameState.WAITING));
        assertEquals(waitingSince,
                jdbcTemplate.queryForObject(tsQuery, Timestamp.class, f.getFrameId()));

        assertTrue(
                frameDao.updateFrameState(frameDao.getFrame(f.getFrameId()), FrameState.RUNNING));
        assertNotEquals(waitingSince,
                jdbcTemplate.queryForObject(tsQuery, Timestamp.class, f.getFrameId()));
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testFailUpdateFrameState() {
        JobDetail job = launchJob();
        FrameInterface f = frameDao.findFrame(job, "0001-pass_1");

        /** Change the version so the update fails **/
        jdbcTemplate.update("UPDATE frame SET int_version = int_version + 1 WHERE pk_frame=?",

                f.getFrameId());

        assertEquals(false, frameDao.updateFrameState(f, FrameState.RUNNING));
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testUpdateFrameStarted() {

        DispatchHost host = createHost();
        JobDetail job = launchJob();
        FrameDetail frame = frameDao.findFrameDetail(job, "0001-pass_1_preprocess");
        DispatchFrame fd = frameDao.getDispatchFrame(frame.getId());
        VirtualProc proc = new VirtualProc();
        proc.allocationId = host.allocationId;
        proc.coresReserved = 100;
        proc.hostId = host.id;
        proc.hostName = host.name;
        proc.jobId = job.id;
        proc.frameId = frame.id;
        proc.layerId = frame.layerId;
        proc.showId = frame.showId;

        assertEquals(FrameState.WAITING, frame.state);

        procDao.insertVirtualProc(proc);
        procDao.verifyRunningProc(proc.getId(), frame.getId());
        frameDao.updateFrameStarted(proc, fd);
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testUpdateFrameStartedRefusesDelayedLayer() {

        DispatchHost host = createHost();
        JobDetail job = launchJob();
        FrameDetail frame = frameDao.findFrameDetail(job, "0001-pass_1_preprocess");
        DispatchFrame fd = frameDao.getDispatchFrame(frame.getId());
        VirtualProc proc = new VirtualProc();
        proc.allocationId = host.allocationId;
        proc.coresReserved = 100;
        proc.hostId = host.id;
        proc.hostName = host.name;
        proc.jobId = job.id;
        proc.frameId = frame.id;
        proc.layerId = frame.layerId;
        proc.showId = frame.showId;

        procDao.insertVirtualProc(proc);
        procDao.verifyRunningProc(proc.getId(), frame.getId());

        // The reservation update is the authoritative start-after gate: a layer delayed into the
        // future must refuse to start frames even when reached outside the dispatch queries.
        jdbcTemplate.update(
                "UPDATE layer SET ts_start_after = current_timestamp + interval '5 minutes' "
                        + "WHERE pk_layer=?",
                frame.getLayerId());

        try {
            frameDao.updateFrameStarted(proc, fd);
            fail("Expected FrameReservationException for a delayed layer");
        } catch (FrameReservationException e) {
            // Expected: the layer's start-after gate is in the future.
        }

        // Once the gate is in the past the same frame starts normally.
        jdbcTemplate
                .update("UPDATE layer SET ts_start_after = current_timestamp - interval '1 minute' "
                        + "WHERE pk_layer=?", frame.getLayerId());
        frameDao.updateFrameStarted(proc, fd);
    }

    /**
     * Exit status conventionally emitted by RQD for a license shortage and used here as the status
     * an operator would configure in dispatcher.layer_delay.rules.
     */
    private static final int LICENSE_EXIT_STATUS = 330;

    private VirtualProc buildProc(DispatchHost host, JobDetail job, FrameDetail frame) {
        VirtualProc proc = new VirtualProc();
        proc.allocationId = host.allocationId;
        proc.coresReserved = 100;
        proc.hostId = host.id;
        proc.hostName = host.name;
        proc.jobId = job.id;
        proc.frameId = frame.id;
        proc.layerId = frame.layerId;
        proc.showId = frame.showId;
        return proc;
    }

    /**
     * Puts the frame back in WAITING carrying the given stored exit status, so the next
     * updateFrameStarted exercises the retry-exclusion list against that status.
     */
    private void rewindFrameWithExitStatus(FrameInterface frame, int exitStatus) {
        jdbcTemplate.update("UPDATE frame SET str_state=?, int_exit_status=? WHERE pk_frame=?",
                FrameState.WAITING.toString(), exitStatus, frame.getFrameId());
    }

    private int getRetries(FrameInterface frame) {
        return jdbcTemplate.queryForObject("SELECT int_retries FROM frame WHERE pk_frame=?",
                Integer.class, frame.getFrameId());
    }

    private Environment environmentWithDelayRules(String rules) {
        StandardEnvironment testEnv = new StandardEnvironment();
        testEnv.getPropertySources().addFirst(new MapPropertySource("layerDelayRules",
                Collections.<String, Object>singletonMap("dispatcher.layer_delay.rules", rules)));
        return testEnv;
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testUpdateFrameStartedRetryExclusions() {

        DispatchHost host = createHost();
        JobDetail job = launchJob();
        FrameDetail frame = frameDao.findFrameDetail(job, "0001-pass_1_preprocess");
        VirtualProc proc = buildProc(host, job, frame);

        procDao.insertVirtualProc(proc);
        procDao.verifyRunningProc(proc.getId(), frame.getId());

        // An ordinary failure exit status consumes a retry.
        rewindFrameWithExitStatus(frame, 1);
        frameDao.updateFrameStarted(proc, frameDao.getDispatchFrame(frame.getId()));
        assertEquals(1, getRetries(frame));

        // A hardware/dispatch status on the exclusion list does not: the frame keeps its retry
        // budget for genuine failures. Also covers the Integer[] <> ALL(?) array binding.
        rewindFrameWithExitStatus(frame, Dispatcher.EXIT_STATUS_DOWN_HOST);
        frameDao.updateFrameStarted(proc, frameDao.getDispatchFrame(frame.getId()));
        assertEquals(1, getRetries(frame));

        rewindFrameWithExitStatus(frame, Dispatcher.EXIT_STATUS_FRAME_ORPHAN);
        frameDao.updateFrameStarted(proc, frameDao.getDispatchFrame(frame.getId()));
        assertEquals(1, getRetries(frame));
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testUpdateFrameStartedAfterHostLockKillKeepsRetries() {

        DispatchHost host = createHost();
        JobDetail job = launchJob();
        FrameDetail frame = frameDao.findFrameDetail(job, "0001-pass_1_preprocess");
        VirtualProc proc = buildProc(host, job, frame);

        procDao.insertVirtualProc(proc);
        procDao.verifyRunningProc(proc.getId(), frame.getId());

        rewindFrameWithExitStatus(frame, Dispatcher.EXIT_STATUS_HOST_LOCKED);
        frameDao.updateFrameStarted(proc, frameDao.getDispatchFrame(frame.getId()));
        assertEquals(0, getRetries(frame));
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testUpdateFrameStartedRetryExcludesLayerDelayStatuses() {

        DispatchHost host = createHost();
        JobDetail job = launchJob();
        FrameDetail frame = frameDao.findFrameDetail(job, "0001-pass_1_preprocess");
        VirtualProc proc = buildProc(host, job, frame);

        procDao.insertVirtualProc(proc);
        procDao.verifyRunningProc(proc.getId(), frame.getId());

        // dispatcher.layer_delay.rules is empty by default, so the status is an ordinary failure
        // and consumes a retry.
        rewindFrameWithExitStatus(frame, LICENSE_EXIT_STATUS);
        frameDao.updateFrameStarted(proc, frameDao.getDispatchFrame(frame.getId()));
        assertEquals(1, getRetries(frame));

        // Configuring the same status for automatic layer backoff adds it to the exclusion list:
        // a delayed frame retries indefinitely instead of burning its retry budget.
        FrameDaoJdbc delayAwareDao = new FrameDaoJdbc(environmentWithDelayRules("330:5"));
        delayAwareDao.setJdbcTemplate(jdbcTemplate);

        rewindFrameWithExitStatus(frame, LICENSE_EXIT_STATUS);
        delayAwareDao.updateFrameStarted(proc, frameDao.getDispatchFrame(frame.getId()));
        assertEquals(1, getRetries(frame));

        // The configured status is the only addition; everything else still counts.
        rewindFrameWithExitStatus(frame, 1);
        delayAwareDao.updateFrameStarted(proc, frameDao.getDispatchFrame(frame.getId()));
        assertEquals(2, getRetries(frame));
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testUpdateFrameStopped() {

        DispatchHost host = createHost();
        JobDetail job = launchJob();

        FrameDetail frame = frameDao.findFrameDetail(job, "0001-pass_1_preprocess");
        DispatchFrame fd = frameDao.getDispatchFrame(frame.getId());

        assertEquals("0001-pass_1_preprocess", frame.getName());
        assertEquals(FrameState.WAITING, frame.state);

        VirtualProc proc = new VirtualProc();
        proc.allocationId = host.allocationId;
        proc.coresReserved = 100;
        proc.hostId = host.id;
        proc.hostName = host.name;
        proc.jobId = job.id;
        proc.frameId = frame.id;
        proc.layerId = frame.layerId;
        proc.showId = frame.showId;

        procDao.insertVirtualProc(proc);
        procDao.verifyRunningProc(proc.getId(), frame.getId());

        frameDao.updateFrameStarted(proc, fd);

        try {
            Thread.sleep(1001);
        } catch (InterruptedException e) {
            // TODO Auto-generated catch block
            e.printStackTrace();
        }

        DispatchFrame fd2 = frameDao.getDispatchFrame(frame.getId());
        assertTrue(frameDao.updateFrameStopped(fd2, FrameState.DEAD, 1, 1000l, 0));

        assertEquals(FrameState.DEAD.toString(), jdbcTemplate.queryForObject(
                "SELECT str_state FROM frame WHERE pk_frame=?", String.class, frame.getFrameId()));
    }

    /** Release the job's pass_1 frames from their dependency, so they are WAITING. */
    private void releasePass1(JobDetail job) {
        jdbcTemplate.update("UPDATE frame SET int_depend_count = 0 "
                + "WHERE pk_job = ? AND str_name LIKE '%-pass_1'", job.getJobId());
    }

    /** Mark the named frame of the job RUNNING, as a dispatch would, and read it back. */
    private DispatchFrame runningFrame(JobDetail job, String name) {
        FrameDetail frame = frameDao.findFrameDetail(job, name);
        jdbcTemplate.update("UPDATE frame SET str_state = 'RUNNING', "
                + "ts_started = current_timestamp WHERE pk_frame = ?", frame.getFrameId());
        return frameDao.getDispatchFrame(frame.getId());
    }

    private long memRetry(FrameInterface frame) {
        return jdbcTemplate.queryForObject("SELECT int_mem_retry FROM frame WHERE pk_frame=?",
                Long.class, frame.getFrameId());
    }

    private void setMemRetry(FrameInterface frame, long memKb) {
        jdbcTemplate.update("UPDATE frame SET int_mem_retry = ? WHERE pk_frame = ?", memKb,
                frame.getFrameId());
    }

    @Test
    @Transactional
    @Rollback(true)
    public void aSuccessClearsTheRetryFloorAndAFailureKeepsIt() {
        JobDetail job = launchJob();
        releasePass1(job);
        DispatchFrame failed = runningFrame(job, "0001-pass_1");
        DispatchFrame succeeded = runningFrame(job, "0002-pass_1");
        setMemRetry(failed, CueUtil.GB8);
        setMemRetry(succeeded, CueUtil.GB8);

        assertTrue(frameDao.updateFrameStopped(failed, FrameState.WAITING, 33, 1000L, 0));
        assertTrue(frameDao.updateFrameStopped(succeeded, FrameState.SUCCEEDED, 0, 1000L, 0));

        assertEquals(CueUtil.GB8, memRetry(failed));
        assertEquals(0L, memRetry(succeeded));
    }

    @Test
    @Transactional
    @Rollback(true)
    public void theStopWritesTheRetryFloorAndNeverLowersIt() {
        JobDetail job = launchJob();
        releasePass1(job);
        DispatchFrame oomed = runningFrame(job, "0001-pass_1");
        DispatchFrame floored = runningFrame(job, "0002-pass_1");
        setMemRetry(floored, CueUtil.GB16);

        assertTrue(frameDao.updateFrameStopped(oomed, FrameState.WAITING, 33, 1000L, CueUtil.GB8));
        assertTrue(
                frameDao.updateFrameStopped(floored, FrameState.WAITING, 33, 1000L, CueUtil.GB8));

        assertEquals(CueUtil.GB8, memRetry(oomed));
        assertEquals(CueUtil.GB16, memRetry(floored));
    }

    @Test
    @Transactional
    @Rollback(true)
    public void theBatchedStopWritesTheRetryFloor() {
        JobDetail job = launchJob();
        releasePass1(job);
        DispatchFrame oomed = runningFrame(job, "0001-pass_1");
        DispatchFrame succeeded = runningFrame(job, "0002-pass_1");
        setMemRetry(succeeded, CueUtil.GB8);
        FrameCompleteReport report = FrameCompleteReport.newBuilder()
                .setFrame(RunningFrameInfo.newBuilder().setMaxRss(1000L).build()).build();

        boolean[] won = frameDao.batchUpdateFramesStopped(Arrays.asList(
                new QueuedFrameCompletion(report, null, null, null, null, oomed, FrameState.WAITING,
                        33, CueUtil.GB8),
                new QueuedFrameCompletion(report, null, null, null, null, succeeded,
                        FrameState.SUCCEEDED, 0, CueUtil.GB16)));

        assertTrue(won[0] && won[1]);
        assertEquals("the OOMed frame waits with its floor", CueUtil.GB8, memRetry(oomed));
        assertEquals("a success clears the floor", 0L, memRetry(succeeded));
    }

    @Test
    @Transactional
    @Rollback(true)
    public void theRssPercentileCountsOnlySucceededFramesWithRss() {
        JobDetail job = launchJob();
        releasePass1(job);
        String layerId = frameDao.findFrameDetail(job, "0001-pass_1").getLayerId();
        // Frames 1-8 succeed at 1G..8G; 9 succeeds without rss; 10 dies at 500G.
        for (int i = 1; i <= 8; i++) {
            jdbcTemplate.update(
                    "UPDATE frame SET str_state = 'SUCCEEDED', int_mem_max_used = ? "
                            + "WHERE pk_layer = ? AND str_name = ?",
                    i * CueUtil.GB, layerId, String.format("%04d-pass_1", i));
        }
        jdbcTemplate.update("UPDATE frame SET str_state = 'SUCCEEDED', int_mem_max_used = 0 "
                + "WHERE pk_layer = ? AND str_name = '0009-pass_1'", layerId);
        jdbcTemplate.update(
                "UPDATE frame SET str_state = 'DEAD', int_mem_max_used = ? "
                        + "WHERE pk_layer = ? AND str_name = '0010-pass_1'",
                500 * CueUtil.GB, layerId);

        Map<String, Long> pct =
                maestroDao.getSucceededRssPercentile(Arrays.asList(layerId, "no-such-layer"), 0.9);

        // percentile_cont(0.9) over 1G..8G = 7.3G.
        assertEquals(1, pct.size());
        assertEquals(7.3 * CueUtil.GB, pct.get(layerId), 1.0);
    }

    @Test
    @Transactional
    @Rollback(true)
    public void schedulableHostsCountRunningFramesNotPhysicalCpus() {
        DispatchHost host = createHost();
        jdbcTemplate.update("UPDATE host SET int_procs = 2 WHERE pk_host = ?", host.id);
        assertEquals("an idle two-socket host runs nothing", 0, runningProcs(host));

        JobDetail job = launchJob();
        FrameDetail frame = frameDao.findFrameDetail(job, "0001-pass_1_preprocess");
        procDao.insertVirtualProc(buildProc(host, job, frame));
        assertEquals(1, runningProcs(host));
    }

    private int runningProcs(DispatchHost host) {
        return maestroDao.getSchedulableHosts().stream().filter(h -> h.hostId.equals(host.id))
                .findFirst().orElseThrow(AssertionError::new).runningProcs;
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testUpdateFrameFixed() {

        DispatchHost host = createHost();
        JobDetail job = launchJob();
        FrameDetail frame = frameDao.findFrameDetail(job, "0001-pass_1_preprocess");
        DispatchFrame fd = frameDao.getDispatchFrame(frame.getId());

        assertEquals("0001-pass_1_preprocess", frame.getName());
        assertEquals(FrameState.WAITING, frame.state);

        VirtualProc proc = new VirtualProc();
        proc.allocationId = host.allocationId;
        proc.coresReserved = 100;
        proc.hostId = host.id;
        proc.hostName = host.name;
        proc.jobId = job.id;
        proc.frameId = frame.id;
        proc.layerId = frame.layerId;
        proc.showId = frame.showId;

        procDao.insertVirtualProc(proc);
        procDao.verifyRunningProc(proc.getId(), frame.getId());
        frameDao.updateFrameStarted(proc, fd);

        try {
            Thread.sleep(1001);
        } catch (InterruptedException e) {
            // TODO Auto-generated catch block
            e.printStackTrace();
        }
        frameDao.updateFrameState(frame, FrameState.WAITING);
        frameDao.updateFrameFixed(proc, frame);

        assertEquals(FrameState.RUNNING.toString(), jdbcTemplate.queryForObject(
                "SELECT str_state FROM frame WHERE pk_frame=?", String.class, frame.getFrameId()));
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testGetDispatchFrame() {
        DispatchHost host = createHost();
        JobDetail job = launchJob();
        FrameDetail frame = frameDao.findFrameDetail(job, "0001-pass_1");

        VirtualProc proc = new VirtualProc();
        proc.allocationId = host.allocationId;
        proc.coresReserved = 100;
        proc.hostId = host.id;
        proc.hostName = host.name;
        proc.jobId = job.id;
        proc.frameId = frame.id;
        proc.layerId = frame.layerId;
        proc.showId = frame.showId;

        procDao.insertVirtualProc(proc);
        procDao.verifyRunningProc(proc.getId(), frame.getId());

        DispatchFrame dframe = frameDao.getDispatchFrame(frame.id);
        assertEquals(dframe.id, frame.id);
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testMarkFrameAsWaiting() {
        JobDetail job = launchJob();

        FrameInterface f = frameDao.findFrameDetail(job, "0001-pass_1");
        assertEquals(Integer.valueOf(1),
                jdbcTemplate.queryForObject("SELECT int_depend_count FROM frame WHERE pk_frame=?",
                        Integer.class, f.getFrameId()));

        frameDao.markFrameAsWaiting(f);
        assertEquals(Integer.valueOf(0),
                jdbcTemplate.queryForObject("SELECT int_depend_count FROM frame WHERE pk_frame=?",
                        Integer.class, f.getFrameId()));
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testMarkFrameAsDepend() {
        JobDetail job = launchJob();

        FrameInterface f = frameDao.findFrameDetail(job, "0001-pass_1");
        assertEquals(Integer.valueOf(1),
                jdbcTemplate.queryForObject("SELECT int_depend_count FROM frame WHERE pk_frame=?",
                        Integer.class, f.getFrameId()));

        assertTrue(jdbcTemplate.queryForObject(
                "SELECT b_active FROM depend WHERE pk_layer_depend_er=?", Boolean.class,
                f.getLayerId()));

        frameDao.markFrameAsWaiting(f);
        assertEquals(Integer.valueOf(0),
                jdbcTemplate.queryForObject("SELECT int_depend_count FROM frame WHERE pk_frame=?",
                        Integer.class, f.getFrameId()));

        /*
         * Need to grab new version of frame object once the state has changed.
         */
        f = frameDao.findFrameDetail(job, "0001-pass_1");

        frameDao.markFrameAsDepend(f);
        assertEquals(Integer.valueOf(1),
                jdbcTemplate.queryForObject("SELECT int_depend_count FROM frame WHERE pk_frame=?",
                        Integer.class, f.getFrameId()));
    }

    @Test(expected = org.springframework.dao.EmptyResultDataAccessException.class)
    @Transactional
    @Rollback(true)
    public void testFindLongestFrame() {
        JobDetail job = launchJob();
        frameDao.findLongestFrame(job);
    }

    @Test(expected = org.springframework.dao.EmptyResultDataAccessException.class)
    @Transactional
    @Rollback(true)
    public void testFindShortestFrame() {
        JobDetail job = launchJob();
        frameDao.findShortestFrame(job);
    }

    @Test(expected = org.springframework.dao.EmptyResultDataAccessException.class)
    @Transactional
    @Rollback(true)
    public void findHighestMemoryFrame() {
        JobDetail job = launchJob();
        frameDao.findHighestMemoryFrame(job);
    }

    @Test(expected = org.springframework.dao.EmptyResultDataAccessException.class)
    @Transactional
    @Rollback(true)
    public void findLowestMemoryFrame() {
        JobDetail job = launchJob();
        frameDao.findLowestMemoryFrame(job);
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testGetDependentFrames() {
        JobDetail job = launchJob();
        FrameInterface frame_a = frameDao.findFrame(job, "0001-pass_1");
        FrameInterface frame_b = frameDao.findFrame(job, "0002-pass_1");

        dependManager.createDepend(new FrameOnFrame(frame_a, frame_b));

        assertEquals(1,
                frameDao.getDependentFrames(dependManager.getWhatDependsOn(frame_b).get(0)).size(),
                1);
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testGetResourceUsage() {
        DispatchHost host = createHost();
        JobDetail job = launchJob();
        FrameDetail frame = frameDao.findFrameDetail(job, "0001-pass_1");

        VirtualProc proc = new VirtualProc();
        proc.allocationId = host.allocationId;
        proc.coresReserved = 100;
        proc.hostId = host.id;
        proc.hostName = host.name;
        proc.jobId = job.id;
        proc.frameId = frame.id;
        proc.layerId = frame.layerId;
        proc.showId = frame.showId;

        procDao.insertVirtualProc(proc);
        procDao.verifyRunningProc(proc.getId(), frame.getId());

        DispatchFrame dframe = frameDao.getDispatchFrame(frame.id);
        frameDao.getResourceUsage(dframe);
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testUpdateFrameClearedIfRunning() {
        DispatchHost host = createHost();
        JobDetail job = launchJob();
        // pass_1 depends on pass_1_preprocess, so its frames are DEPEND and cannot be started.
        FrameDetail frame = frameDao.findFrameDetail(job, "0001-pass_1_preprocess");

        VirtualProc proc = new VirtualProc();
        proc.allocationId = host.allocationId;
        proc.coresReserved = 100;
        proc.hostId = host.id;
        proc.hostName = host.name;
        proc.jobId = job.id;
        proc.frameId = frame.id;
        proc.layerId = frame.layerId;
        proc.showId = frame.showId;

        DispatchFrame dframe = frameDao.getDispatchFrame(frame.id);
        procDao.insertVirtualProc(proc);
        procDao.verifyRunningProc(proc.getId(), frame.getId());
        dframe.version = frameDao.updateFrameStarted(proc, dframe);

        /*
         * Only frames without active procs can be cleared.
         */
        assertFalse(frameDao.updateFrameClearedIfRunning(dframe));

        dispatchSupport.unbookProc(proc);
        assertTrue(frameDao.updateFrameClearedIfRunning(dframe));

        /*
         * The frame is WAITING at a new version now, so the same run cannot clear it twice.
         */
        assertFalse(frameDao.updateFrameClearedIfRunning(dframe));
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testGetStaleCheckpoints() {

        DispatchHost host = createHost();
        JobDetail job = launchJob();
        FrameDetail frame = frameDao.findFrameDetail(job, "0001-pass_1_preprocess");

        assertEquals(0, frameDao.getStaleCheckpoints(300).size());
        jdbcTemplate.update("UPDATE frame SET str_state = ?, "
                + "ts_stopped = current_timestamp - interval '400' second WHERE pk_frame = ?",
                FrameState.CHECKPOINT.toString(), frame.getFrameId());
        assertEquals(1, frameDao.getStaleCheckpoints(300).size());
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testSetCheckpointState() {

        DispatchHost host = createHost();
        JobDetail job = launchJob();
        FrameDetail frame = frameDao.findFrameDetail(job, "0001-pass_1_preprocess");

        frameDao.updateFrameCheckpointState(frame, CheckpointState.ENABLED);

        String state = jdbcTemplate.queryForObject(
                "SELECT str_checkpoint_state FROM frame WHERE pk_frame=?", String.class,
                frame.getFrameId());

        assertEquals(CheckpointState.ENABLED.toString(), state);

        /**
         * To set a checkpoint complete the frame state must be in the checkpoint state.
         */
        frameDao.updateFrameState(frame, FrameState.CHECKPOINT);
        jdbcTemplate.update(
                "UPDATE frame SET ts_started=current_timestamp, ts_stopped=current_timestamp + INTERVAL '20' second WHERE pk_frame=?",
                frame.getFrameId());

        assertTrue(frameDao.updateFrameCheckpointState(frame, CheckpointState.COMPLETE));
        Map<String, Object> result = jdbcTemplate.queryForMap(
                "SELECT int_checkpoint_count FROM frame WHERE pk_frame=?", frame.getFrameId());

        Integer checkPointCount = (Integer) result.get("int_checkpoint_count");
        assertEquals(1, checkPointCount.intValue());
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testIsFrameComplete() {

        DispatchHost host = createHost();
        JobDetail job = launchJob();
        FrameDetail frame = frameDao.findFrameDetail(job, "0001-pass_1_preprocess");

        frameDao.updateFrameState(frame, FrameState.EATEN);
        assertTrue(frameDao.isFrameComplete(frame));

        frame = frameDao.findFrameDetail(job, "0001-pass_1_preprocess");
        frameDao.updateFrameState(frame, FrameState.SUCCEEDED);
        assertTrue(frameDao.isFrameComplete(frame));

        frame = frameDao.findFrameDetail(job, "0001-pass_1_preprocess");
        frameDao.updateFrameState(frame, FrameState.WAITING);
        assertFalse(frameDao.isFrameComplete(frame));
    }

    private FrameStateDisplayOverride createFrameStateDisplayOverride(FrameState state, String text,
            int red, int green, int blue) {
        FrameStateDisplayOverride override = FrameStateDisplayOverride.newBuilder().setState(state)
                .setText(text).setColor(FrameStateDisplayOverride.RGB.newBuilder().setRed(red)
                        .setGreen(green).setBlue(blue).build())
                .build();

        return override;
    }

    @Test
    @Transactional
    @Rollback(true)
    public void testUpdateFrameOverride() {
        JobDetail job = launchJob();
        FrameDetail frame = frameDao.findFrameDetail(job, "0001-pass_1_preprocess");

        // Create override
        FrameStateDisplayOverride override =
                createFrameStateDisplayOverride(FrameState.SUCCEEDED, "FINISHED", 200, 200, 123);
        frameDao.setFrameStateDisplayOverride(frame.getFrameId(), override);
        FrameStateDisplayOverrideSeq results =
                frameDao.getFrameStateDisplayOverrides(frame.getFrameId());
        assertEquals(1, results.getOverridesCount());
        assertEquals(override, results.getOverridesList().get(0));

        // Try to update override
        FrameStateDisplayOverride overrideUpdate =
                createFrameStateDisplayOverride(FrameState.SUCCEEDED, "DONE", 100, 100, 100);
        frameDao.updateFrameStateDisplayOverride(frame.getFrameId(), overrideUpdate);
        results = frameDao.getFrameStateDisplayOverrides(frame.getFrameId());
        assertEquals(1, results.getOverridesCount());
        assertEquals(overrideUpdate, results.getOverridesList().get(0));
    }

    /** Job whose pass_1 frames have no dependencies, so several frames start out WAITING. */
    private JobDetail launchDispatchJob() {
        jobLauncher.testMode = true;
        jobLauncher.launch(new File("src/test/resources/conf/jobspec/jobspec_dispatch_test.xml"));
        return jobManager.findJobDetail("pipe-dev.cue-testuser_shell_dispatch_test_v1");
    }

    private String readFrameState(String frameId) {
        return jdbcTemplate.queryForObject("SELECT str_state FROM frame WHERE pk_frame=?",
                String.class, frameId);
    }

    private int readFrameVersion(String frameId) {
        return jdbcTemplate.queryForObject("SELECT int_version FROM frame WHERE pk_frame=?",
                Integer.class, frameId);
    }

    /** Completion resolved at report time, as the scheduler's flush queues them. */
    private QueuedFrameCompletion completion(DispatchFrame frame, VirtualProc proc, long maxRss) {
        FrameCompleteReport report = FrameCompleteReport.newBuilder()
                .setFrame(RunningFrameInfo.newBuilder().setMaxRss(maxRss).build()).setExitStatus(0)
                .build();
        return new QueuedFrameCompletion(report, proc, null, null, null, frame,
                FrameState.SUCCEEDED, 0);
    }

    /**
     * batchUpdateFramesStarted transitions the winners WAITING -> RUNNING with the proc's resources
     * stamped, and a frame whose version moved on after the planning snapshot is a clean 0-row
     * loser: untouched, no retry burned, mask false.
     */
    @Test
    @Transactional
    @Rollback(true)
    public void testBatchUpdateFramesStartedFencesStaleVersion() {
        DispatchHost host = createHost();
        JobDetail job = launchDispatchJob();
        FrameDetail detail1 = frameDao.findFrameDetail(job, "0001-pass_1");
        FrameDetail detail2 = frameDao.findFrameDetail(job, "0002-pass_1");
        DispatchFrame frame1 = frameDao.getDispatchFrame(detail1.getId());
        DispatchFrame frame2 = frameDao.getDispatchFrame(detail2.getId());
        VirtualProc proc1 = buildProc(host, job, detail1);
        VirtualProc proc2 = buildProc(host, job, detail2);

        // Fresh frames carry int_exit_status=-1, which is on the retry-exclusion list; stamp a
        // genuine failure status so the retry-consumption assertions below are meaningful.
        jdbcTemplate.update("UPDATE frame SET int_exit_status = 1 WHERE pk_frame IN (?, ?)",
                frame1.getFrameId(), frame2.getFrameId());

        // A competing writer bumps frame2 after our planning snapshot.
        jdbcTemplate.update("UPDATE frame SET int_version = int_version + 1 WHERE pk_frame=?",
                frame2.getFrameId());

        boolean[] won = frameDao.batchUpdateFramesStarted(
                Arrays.asList(new FrameBooking(frame1, proc1), new FrameBooking(frame2, proc2)));

        assertTrue(won[0]);
        assertFalse(won[1]);

        // Winner: RUNNING, proc resources stamped, version fenced forward, one retry consumed.
        assertEquals(FrameState.RUNNING.toString(), readFrameState(frame1.getFrameId()));
        assertEquals(frame1.version + 1, readFrameVersion(frame1.getFrameId()));
        assertEquals(host.getName(), jdbcTemplate.queryForObject(
                "SELECT str_host FROM frame WHERE pk_frame=?", String.class, frame1.getFrameId()));
        assertEquals(Integer.valueOf(1),
                jdbcTemplate.queryForObject("SELECT int_retries FROM frame WHERE pk_frame=?",
                        Integer.class, frame1.getFrameId()));

        // Loser: still WAITING and its retry budget untouched.
        assertEquals(FrameState.WAITING.toString(), readFrameState(frame2.getFrameId()));
        assertEquals(Integer.valueOf(0),
                jdbcTemplate.queryForObject("SELECT int_retries FROM frame WHERE pk_frame=?",
                        Integer.class, frame2.getFrameId()));
    }

    /**
     * batchUpdateFramesStopped stops the winners (state + exit status + maxRss recorded) while a
     * completion carrying a version older than the frame's current one loses cleanly and leaves the
     * frame RUNNING for whoever owns it now.
     */
    @Test
    @Transactional
    @Rollback(true)
    public void testBatchUpdateFramesStoppedFencesStaleVersion() {
        DispatchHost host = createHost();
        JobDetail job = launchDispatchJob();
        FrameDetail detail1 = frameDao.findFrameDetail(job, "0001-pass_1");
        FrameDetail detail2 = frameDao.findFrameDetail(job, "0002-pass_1");
        DispatchFrame frame1 = frameDao.getDispatchFrame(detail1.getId());
        DispatchFrame frame2 = frameDao.getDispatchFrame(detail2.getId());
        VirtualProc proc1 = buildProc(host, job, detail1);
        VirtualProc proc2 = buildProc(host, job, detail2);

        // Arrange: both frames RUNNING via the single-frame start path.
        frameDao.updateFrameStarted(proc1, frame1);
        frameDao.updateFrameStarted(proc2, frame2);

        // frame1's completion carries the post-start version (a win); frame2's still carries the
        // stale pre-start snapshot, as if a kill or retry had already moved the frame on.
        DispatchFrame running1 = frameDao.getDispatchFrame(detail1.getId());
        boolean[] won = frameDao.batchUpdateFramesStopped(
                Arrays.asList(completion(running1, proc1, 4242), completion(frame2, proc2, 1)));

        assertTrue(won[0]);
        assertFalse(won[1]);

        assertEquals(FrameState.SUCCEEDED.toString(), readFrameState(frame1.getFrameId()));
        assertEquals(running1.version + 1, readFrameVersion(frame1.getFrameId()));
        assertEquals(Integer.valueOf(0),
                jdbcTemplate.queryForObject("SELECT int_exit_status FROM frame WHERE pk_frame=?",
                        Integer.class, frame1.getFrameId()));
        assertEquals(Long.valueOf(4242),
                jdbcTemplate.queryForObject("SELECT int_mem_max_used FROM frame WHERE pk_frame=?",
                        Long.class, frame1.getFrameId()));

        // The stale completion did not stop the frame's current run.
        assertEquals(FrameState.RUNNING.toString(), readFrameState(frame2.getFrameId()));
    }
}
