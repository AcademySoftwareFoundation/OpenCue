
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
import org.springframework.mock.env.MockEnvironment;
import org.springframework.test.util.ReflectionTestUtils;

import com.imageworks.spcue.FrameDetail;
import com.imageworks.spcue.JobDetail;
import com.imageworks.spcue.dao.FrameDao;
import com.imageworks.spcue.dao.criteria.FrameSearchFactory;
import com.imageworks.spcue.dao.criteria.FrameSearchInterface;
import com.imageworks.spcue.dispatcher.DispatchQueue;
import com.imageworks.spcue.grpc.job.Frame;
import com.imageworks.spcue.grpc.job.FrameRetryRequest;
import com.imageworks.spcue.grpc.job.FrameRetryResponse;
import com.imageworks.spcue.grpc.job.JobState;
import com.imageworks.spcue.servant.ManageFrame;
import com.imageworks.spcue.service.JobManager;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.never;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.when;

/**
 * FrameInterface.Retry on a finished job, which frame.finished_jobs_readonly guards as it does
 * JobInterface.RetryFrames.
 */
public class ManageFrameRetryTests {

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

    private ManageFrame manageFrame;
    private DispatchQueue manageQueue;

    @Before
    public void setUp() {
        FrameDetail frame = new FrameDetail();
        frame.id = "frame-id";
        frame.jobId = "job-id";
        FrameDao frameDao = mock(FrameDao.class);
        when(frameDao.getFrameDetail("frame-id")).thenReturn(frame);

        JobDetail job = new JobDetail();
        job.state = JobState.FINISHED;
        JobManager jobManager = mock(JobManager.class);
        when(jobManager.getJobDetail("job-id")).thenReturn(job);

        FrameSearchFactory frameSearchFactory = mock(FrameSearchFactory.class);
        when(frameSearchFactory.create(frame)).thenReturn(mock(FrameSearchInterface.class));

        manageQueue = mock(DispatchQueue.class);
        manageFrame = new ManageFrame();
        manageFrame.setFrameDao(frameDao);
        manageFrame.setJobManager(jobManager);
        manageFrame.setManageQueue(manageQueue);
        manageFrame.setFrameSearchFactory(frameSearchFactory);
    }

    private CapturingObserver<FrameRetryResponse> retry(String readonly) {
        ReflectionTestUtils.setField(manageFrame, "env",
                new MockEnvironment().withProperty("frame.finished_jobs_readonly", readonly));
        CapturingObserver<FrameRetryResponse> observer = new CapturingObserver<>();
        manageFrame.retry(FrameRetryRequest.newBuilder()
                .setFrame(Frame.newBuilder().setId("frame-id")).build(), observer);
        return observer;
    }

    @Test
    public void testRejectsRetryOnFinishedJobWhenReadonly() {
        CapturingObserver<FrameRetryResponse> observer = retry("true");

        assertEquals(Status.Code.FAILED_PRECONDITION,
                Status.fromThrowable(observer.error).getCode());
        assertFalse(observer.completed);
        verify(manageQueue, never()).execute(any());
    }

    @Test
    public void testRetriesFinishedJobWhenNotReadonly() {
        CapturingObserver<FrameRetryResponse> observer = retry("false");

        assertNull(observer.error);
        assertTrue(observer.completed);
        verify(manageQueue).execute(any());
    }
}
