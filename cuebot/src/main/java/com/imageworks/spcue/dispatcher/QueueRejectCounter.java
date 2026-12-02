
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

import java.util.concurrent.RejectedExecutionHandler;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicLong;

import org.apache.logging.log4j.LogManager;
import org.apache.logging.log4j.Logger;

/**
 * Rejection handler that drops the task, counts it, and logs a summary of drops at most once per
 * {@link #LOG_INTERVAL_MS}, so a saturated queue is visible without flooding the log.
 */
public class QueueRejectCounter implements RejectedExecutionHandler {

    private static final Logger logger = LogManager.getLogger(QueueRejectCounter.class);
    static final long LOG_INTERVAL_MS = TimeUnit.SECONDS.toMillis(10);

    private final String queueName;
    private final AtomicLong rejectCounter = new AtomicLong(0);
    private final AtomicLong droppedSinceLog = new AtomicLong(0);
    private final AtomicLong lastLogMs = new AtomicLong(0);

    public QueueRejectCounter(String queueName) {
        this.queueName = queueName;
    }

    @Override
    public void rejectedExecution(Runnable r, ThreadPoolExecutor executor) {
        rejectCounter.getAndIncrement();
        droppedSinceLog.getAndIncrement();
        long now = System.currentTimeMillis();
        long last = lastLogMs.get();
        if (now - last >= LOG_INTERVAL_MS && lastLogMs.compareAndSet(last, now)) {
            logger.warn(
                    "{}: queue full, dropped {} task(s) since last report (latest: {}); "
                            + "{} queued, {} active threads",
                    queueName, droppedSinceLog.getAndSet(0), r.getClass().getSimpleName(),
                    executor.getQueue().size(), executor.getActiveCount());
        }
    }

    public long getRejectCount() {
        return rejectCounter.get();
    }

    public void clear() {
        rejectCounter.set(0);
    }

}
