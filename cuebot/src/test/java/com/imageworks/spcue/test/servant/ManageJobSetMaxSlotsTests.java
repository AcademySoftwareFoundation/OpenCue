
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

package com.imageworks.spcue.test.servant;

import io.grpc.stub.StreamObserver;
import org.junit.Before;
import org.junit.Test;
import org.springframework.mock.env.MockEnvironment;
import org.springframework.test.util.ReflectionTestUtils;

import com.imageworks.spcue.JobDetail;
import com.imageworks.spcue.JobEntity;
import com.imageworks.spcue.dao.JobDao;
import com.imageworks.spcue.grpc.job.Job;
import com.imageworks.spcue.grpc.job.JobSetMaxSlotsRequest;
import com.imageworks.spcue.grpc.job.JobSetMaxSlotsResponse;
import com.imageworks.spcue.grpc.job.JobState;
import com.imageworks.spcue.servant.ManageJob;
import com.imageworks.spcue.service.JobManager;
import com.imageworks.spcue.service.JobManagerSupport;

import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.mockito.ArgumentMatchers.eq;
import static org.mockito.ArgumentMatchers.same;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.when;

/**
 * setMaxSlots on the single ManageJob instance the gRPC server shares across requests.
 */
public class ManageJobSetMaxSlotsTests {

    private static class CapturingObserver<T> implements StreamObserver<T> {
        Throwable error;
        boolean completed;

        @Override
        public void onNext(T value) {}

        @Override
        public void onError(Throwable t) {
            error = t;
        }

        @Override
        public void onCompleted() {
            completed = true;
        }
    }

    private final JobEntity jobA = new JobEntity("job-a");
    private final JobEntity jobB = new JobEntity("job-b");

    private ManageJob manageJob;
    private JobManager jobManager;
    private JobDao jobDao;

    @Before
    public void setUp() {
        jobManager = mock(JobManager.class);
        jobDao = mock(JobDao.class);
        JobManagerSupport jobManagerSupport = mock(JobManagerSupport.class);
        when(jobManagerSupport.getJobManager()).thenReturn(jobManager);

        manageJob = new ManageJob();
        manageJob.setJobManagerSupport(jobManagerSupport);
        manageJob.setJobDao(jobDao);
        // With finished jobs read-only, the check looks the job up after resolving it and before
        // updating it, which gives the test a point to run another request in between.
        ReflectionTestUtils.setField(manageJob, "env",
                new MockEnvironment().withProperty("frame.finished_jobs_readonly", "true"));

        when(jobManager.getJob("job-a")).thenReturn(jobA);
        when(jobManager.getJob("job-b")).thenReturn(jobB);
        when(jobManager.getJobDetail("job-b")).thenReturn(pendingJob());
    }

    private static JobDetail pendingJob() {
        JobDetail detail = new JobDetail();
        detail.state = JobState.PENDING;
        return detail;
    }

    private static JobSetMaxSlotsRequest request(String jobId, int slots) {
        return JobSetMaxSlotsRequest.newBuilder().setJob(Job.newBuilder().setId(jobId))
                .setVal(slots).build();
    }

    @Test
    public void testUpdatesOwnJobWhenAnotherRequestRunsDuringReadonlyCheck() {
        // Job B's whole request runs while job A's sits between its readonly check and its
        // update, as a concurrent call on the shared servant can.
        CapturingObserver<JobSetMaxSlotsResponse> observerB = new CapturingObserver<>();
        when(jobManager.getJobDetail("job-a")).thenAnswer(invocation -> {
            manageJob.setMaxSlots(request("job-b", 20), observerB);
            return pendingJob();
        });

        CapturingObserver<JobSetMaxSlotsResponse> observerA = new CapturingObserver<>();
        manageJob.setMaxSlots(request("job-a", 10), observerA);

        verify(jobDao).updateMaxSlots(same(jobA), eq(10));
        verify(jobDao).updateMaxSlots(same(jobB), eq(20));
        assertNull(observerA.error);
        assertTrue(observerA.completed);
        assertNull(observerB.error);
        assertTrue(observerB.completed);
    }
}
