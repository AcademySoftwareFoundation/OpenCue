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

import io.grpc.Status;
import io.grpc.stub.StreamObserver;
import org.junit.Before;
import org.junit.Test;

import com.imageworks.spcue.EntityCreationError;
import com.imageworks.spcue.grpc.job.JobLaunchSpecAndWaitRequest;
import com.imageworks.spcue.grpc.job.JobLaunchSpecAndWaitResponse;
import com.imageworks.spcue.grpc.job.JobLaunchSpecRequest;
import com.imageworks.spcue.grpc.job.JobLaunchSpecResponse;
import com.imageworks.spcue.servant.ManageJob;
import com.imageworks.spcue.service.JobLauncher;
import com.imageworks.spcue.service.JobSpec;

import static org.junit.Assert.assertEquals;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.Mockito.doThrow;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.when;

/**
 * Status codes returned by the launch RPCs when the spec is rejected.
 */
public class ManageJobLaunchTests {

    private static class CapturingObserver<T> implements StreamObserver<T> {
        Throwable error;

        @Override
        public void onNext(T value) {}

        @Override
        public void onError(Throwable t) {
            error = t;
        }

        @Override
        public void onCompleted() {}
    }

    private ManageJob manageJob;
    private JobLauncher jobLauncher;

    @Before
    public void setUp() {
        jobLauncher = mock(JobLauncher.class);
        when(jobLauncher.parse(any(String.class))).thenReturn(mock(JobSpec.class));
        manageJob = new ManageJob();
        manageJob.setJobLauncher(jobLauncher);
    }

    @Test
    public void launchSpecRejectsPendingJobAsAlreadyExists() {
        doThrow(new EntityCreationError("The job foo is already pending")).when(jobLauncher)
                .queueAndLaunch(any());

        CapturingObserver<JobLaunchSpecResponse> observer = new CapturingObserver<>();
        manageJob.launchSpec(JobLaunchSpecRequest.newBuilder().setSpec("<spec/>").build(),
                observer);

        assertEquals(Status.Code.ALREADY_EXISTS, Status.fromThrowable(observer.error).getCode());
    }

    @Test
    public void launchSpecAndWaitRejectsPendingJobAsAlreadyExists() {
        doThrow(new EntityCreationError("The job foo is already pending")).when(jobLauncher)
                .launch(any(JobSpec.class));

        CapturingObserver<JobLaunchSpecAndWaitResponse> observer = new CapturingObserver<>();
        manageJob.launchSpecAndWait(
                JobLaunchSpecAndWaitRequest.newBuilder().setSpec("<spec/>").build(), observer);

        assertEquals(Status.Code.ALREADY_EXISTS, Status.fromThrowable(observer.error).getCode());
    }

    @Test
    public void launchSpecKeepsInternalForUnexpectedErrors() {
        doThrow(new RuntimeException("boom")).when(jobLauncher).queueAndLaunch(any());

        CapturingObserver<JobLaunchSpecResponse> observer = new CapturingObserver<>();
        manageJob.launchSpec(JobLaunchSpecRequest.newBuilder().setSpec("<spec/>").build(),
                observer);

        assertEquals(Status.Code.INTERNAL, Status.fromThrowable(observer.error).getCode());
    }
}
