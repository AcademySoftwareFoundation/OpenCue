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

package com.imageworks.spcue.test.dispatcher;

import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;

import org.junit.After;
import org.junit.Before;
import org.junit.Test;

import com.imageworks.spcue.dispatcher.HostReportHandler;
import com.imageworks.spcue.dispatcher.HostReportQueue;
import com.imageworks.spcue.dispatcher.commands.DispatchHandleHostReport;
import com.imageworks.spcue.grpc.report.BootReport;
import com.imageworks.spcue.grpc.report.HostReport;
import com.imageworks.spcue.grpc.report.RenderHost;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertTrue;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.ArgumentMatchers.anyBoolean;
import static org.mockito.ArgumentMatchers.eq;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.never;
import static org.mockito.Mockito.times;
import static org.mockito.Mockito.timeout;
import static org.mockito.Mockito.verify;

/**
 * Unit tests for the latest-report-wins behavior of {@link HostReportQueue}.
 */
public class HostReportQueueTests {

    private HostReportHandler handler;
    private HostReportQueue queue;
    private CountDownLatch release;

    @Before
    public void setUp() throws InterruptedException {
        handler = mock(HostReportHandler.class);
        queue = new HostReportQueue("test", 1, 1, 10);
        queue.setShutdownDrainMs(5000);
        release = new CountDownLatch(1);
        blockWorker();
    }

    @After
    public void tearDown() {
        release.countDown();
        queue.shutdown();
    }

    /** Occupies the single worker so submitted reports stay in the queue. */
    private void blockWorker() throws InterruptedException {
        CountDownLatch started = new CountDownLatch(1);
        queue.execute((Runnable) () -> {
            started.countDown();
            try {
                release.await();
            } catch (InterruptedException e) {
                Thread.currentThread().interrupt();
            }
        });
        assertTrue("blocker did not start", started.await(2, TimeUnit.SECONDS));
    }

    private static HostReport report(String hostname, int freeMem) {
        return HostReport.newBuilder()
                .setHost(RenderHost.newBuilder().setName(hostname).setFreeMem(freeMem)).build();
    }

    private void submit(HostReport report) {
        queue.execute(new DispatchHandleHostReport(report, handler));
    }

    @Test
    public void queuedReportIsReplacedByNewerReportFromSameHost() {
        HostReport a1 = report("hostA", 1);
        HostReport a2 = report("hostA", 2);
        HostReport b1 = report("hostB", 1);

        submit(a1);
        submit(a2);
        submit(b1);
        assertEquals(2, queue.getQueue().size());
        assertEquals(2, queue.getPendingHostCount());

        release.countDown();
        verify(handler, timeout(2000)).handleHostReport(a2, false);
        verify(handler, timeout(2000)).handleHostReport(b1, false);
        verify(handler, never()).handleHostReport(a1, false);
    }

    @Test
    public void reportAfterTaskStartedQueuesNewTask() throws InterruptedException {
        HostReport a1 = report("hostA", 1);
        HostReport a2 = report("hostA", 2);

        submit(a1);
        release.countDown();
        verify(handler, timeout(2000)).handleHostReport(a1, false);

        submit(a2);
        verify(handler, timeout(2000)).handleHostReport(a2, false);
        assertEquals(0, queue.getPendingHostCount());
    }

    @Test
    public void bootReportsAreNeverMerged() {
        HostReport a1 = report("hostA", 1);
        BootReport boot =
                BootReport.newBuilder().setHost(RenderHost.newBuilder().setName("hostA")).build();

        submit(a1);
        queue.execute(new DispatchHandleHostReport(boot, handler));
        assertEquals(2, queue.getQueue().size());

        release.countDown();
        verify(handler, timeout(2000)).handleHostReport(a1, false);
        verify(handler, timeout(2000)).handleHostReport(any(HostReport.class), eq(true));
    }

    @Test
    public void rejectedReportDoesNotBlockLaterReportsFromSameHost() throws InterruptedException {
        release.countDown();
        queue.shutdown();
        queue = new HostReportQueue("test", 1, 1, 1);
        queue.setShutdownDrainMs(5000);
        release = new CountDownLatch(1);
        blockWorker();

        submit(report("hostA", 1)); // fills the only queue slot
        HostReport b1 = report("hostB", 1);
        submit(b1); // rejected
        assertEquals(1, queue.getRejectedTaskCount());
        assertEquals(1, queue.getPendingHostCount());

        release.countDown();
        verify(handler, timeout(2000).times(1)).handleHostReport(any(HostReport.class),
                anyBoolean());

        HostReport b2 = report("hostB", 2);
        submit(b2);
        verify(handler, timeout(2000)).handleHostReport(b2, false);
        verify(handler, times(0)).handleHostReport(b1, false);
    }
}
