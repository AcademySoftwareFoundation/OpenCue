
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

import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.LinkedBlockingQueue;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;

import org.apache.logging.log4j.Logger;
import org.apache.logging.log4j.LogManager;

import com.imageworks.spcue.dispatcher.commands.DispatchHandleHostReport;

/**
 * Thread pool for host reports. A host report is a snapshot of the host, so while a host has a
 * report waiting in the queue, a newer report from the same host replaces it instead of taking
 * another slot.
 */
public class HostReportQueue extends ThreadPoolExecutor {

    private static final Logger logger = LogManager.getLogger(HostReportQueue.class);
    private final QueueRejectCounter rejectCounter;
    private final AtomicBoolean isShutdown = new AtomicBoolean(false);
    private final int queueCapacity;
    private long shutdownDrainMs = 60000;

    // Report tasks waiting in the queue, keyed by hostname. Removed when a task starts running.
    private final ConcurrentHashMap<String, DispatchHandleHostReport> pending =
            new ConcurrentHashMap<>();

    public HostReportQueue(int threadPoolSizeInitial, int threadPoolSizeMax, int queueSize) {
        this("HostReportQueue", threadPoolSizeInitial, threadPoolSizeMax, queueSize);
    }

    /**
     * @param name queue name used in logs
     * @param threadPoolSizeInitial core number of threads
     * @param threadPoolSizeMax maximum number of threads
     * @param queueSize maximum number of tasks waiting in the queue
     */
    public HostReportQueue(String name, int threadPoolSizeInitial, int threadPoolSizeMax,
            int queueSize) {
        super(threadPoolSizeInitial, threadPoolSizeMax, 10, TimeUnit.SECONDS,
                new LinkedBlockingQueue<Runnable>(queueSize));
        this.queueCapacity = queueSize;
        this.rejectCounter = new QueueRejectCounter(name);
        this.setRejectedExecutionHandler((r, executor) -> {
            forget(r);
            rejectCounter.rejectedExecution(r, executor);
        });
    }

    /**
     * Queues a host report. If a report from the same host is still waiting in the queue, it is
     * replaced by this one and no new task is queued. Boot reports are never merged. Reports are
     * dropped while the queue is shutting down.
     *
     * @param newReport the report task to queue
     */
    public void execute(DispatchHandleHostReport newReport) {
        if (isShutdown.get()) {
            // Host reports are safe to drop during shutdown, and processing them could create a
            // burst of new tasks right when the service is trying to drain.
            return;
        }
        if (newReport.isBootReport()) {
            super.execute(newReport);
            return;
        }
        DispatchHandleHostReport queued =
                pending.compute(newReport.getHostname(), (hostname, existing) -> {
                    if (existing != null) {
                        existing.replaceHostReport(newReport.getHostReport());
                        return existing;
                    }
                    return newReport;
                });
        if (queued == newReport) {
            super.execute(newReport);
        }
    }

    /**
     * @return the number of hosts with a report waiting in the queue
     */
    public int getPendingHostCount() {
        return pending.size();
    }

    @Override
    protected void beforeExecute(Thread t, Runnable r) {
        // Once a task starts, later reports for its host must queue a new task. Removing under
        // the map's lock orders this against replaceHostReport in execute(), so the task always
        // runs with the newest report it accepted.
        forget(r);
        super.beforeExecute(t, r);
    }

    private void forget(Runnable r) {
        if (r instanceof DispatchHandleHostReport) {
            DispatchHandleHostReport task = (DispatchHandleHostReport) r;
            if (!task.isBootReport()) {
                pending.remove(task.getHostname(), task);
            }
        }
    }

    public long getRejectedTaskCount() {
        return rejectCounter.getRejectCount();
    }

    public int getQueueCapacity() {
        return queueCapacity;
    }

    public void setShutdownDrainMs(long shutdownDrainMs) {
        this.shutdownDrainMs = shutdownDrainMs;
    }

    public void shutdown() {
        if (!isShutdown.getAndSet(true)) {
            logger.info("Shutting down report pool, currently " + this.getActiveCount()
                    + " active threads, " + this.getQueue().size() + " queued.");
            super.shutdown();
            try {
                if (!super.awaitTermination(shutdownDrainMs, TimeUnit.MILLISECONDS)) {
                    logger.warn("report pool drain timed out after " + shutdownDrainMs + "ms; "
                            + this.getQueue().size() + " queued, " + this.getActiveCount()
                            + " active");
                    super.shutdownNow();
                    if (!super.awaitTermination(5, TimeUnit.SECONDS)) {
                        logger.warn("report pool: failed to terminate after shutdownNow");
                    }
                }
            } catch (InterruptedException e) {
                Thread.currentThread().interrupt();
                super.shutdownNow();
            }
        }
    }

    public boolean isHealthy() {
        return getQueue().remainingCapacity() > 0;
    }
}
