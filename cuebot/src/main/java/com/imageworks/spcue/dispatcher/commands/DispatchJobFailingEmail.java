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

package com.imageworks.spcue.dispatcher.commands;

import java.util.concurrent.atomic.AtomicLong;

import com.imageworks.spcue.JobInterface;
import com.imageworks.spcue.service.EmailSupport;

/**
 * Sends the failing job email off the frame complete path.
 */
public class DispatchJobFailingEmail extends KeyRunnable {
    /*
     * Each email is queued for its own claim of a job's run, and the claim is what keeps a run from
     * being emailed twice. So no two emails share a key: an email still queued for one run would
     * drop the email of the job's next run.
     */
    private static final AtomicLong claims = new AtomicLong();

    private JobInterface job;
    private EmailSupport emailSupport;

    public DispatchJobFailingEmail(JobInterface job, EmailSupport emailSupport) {
        super("disp_job_failing_email_" + job.getJobId() + "_" + claims.incrementAndGet());
        this.job = job;
        this.emailSupport = emailSupport;
    }

    public void run() {
        new DispatchCommandTemplate() {
            public void wrapDispatchCommand() {
                emailSupport.sendFailingEmail(job);
            }
        }.execute();
    }
}
