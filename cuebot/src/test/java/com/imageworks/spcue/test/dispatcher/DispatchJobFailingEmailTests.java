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

import org.junit.Test;

import com.imageworks.spcue.JobInterface;
import com.imageworks.spcue.dispatcher.HealthyThreadPool;
import com.imageworks.spcue.dispatcher.commands.DispatchJobFailingEmail;
import com.imageworks.spcue.dispatcher.commands.KeyRunnable;
import com.imageworks.spcue.service.EmailSupport;

import static org.junit.Assert.assertTrue;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.timeout;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.when;

/**
 * Unit tests for {@link DispatchJobFailingEmail}. No Spring context required.
 */
public class DispatchJobFailingEmailTests {

    @Test
    public void emailOfNextRunIsSentWhileEmailOfLastRunIsQueued() throws InterruptedException {
        HealthyThreadPool pool = new HealthyThreadPool("t1", 6, 3, 100, 1, 1);
        JobInterface job = mock(JobInterface.class);
        when(job.getJobId()).thenReturn("job");
        EmailSupport emailSupport = mock(EmailSupport.class);

        CountDownLatch started = new CountDownLatch(1);
        CountDownLatch release = new CountDownLatch(1);
        try {
            pool.execute(new KeyRunnable("busy") {
                @Override
                public void run() {
                    started.countDown();
                    try {
                        release.await();
                    } catch (InterruptedException e) {
                        Thread.currentThread().interrupt();
                    }
                }
            });
            assertTrue("task did not start", started.await(2, TimeUnit.SECONDS));

            // The job's run is claimed and its email queued, then a retried run is claimed too.
            pool.execute(new DispatchJobFailingEmail(job, emailSupport));
            pool.execute(new DispatchJobFailingEmail(job, emailSupport));
            release.countDown();

            verify(emailSupport, timeout(5000).times(2)).sendFailingEmail(job);
        } finally {
            release.countDown();
            pool.shutdown();
        }
    }
}
