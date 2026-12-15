#  Copyright (c) OpenCue Project Authors
#
#  Licensed under the Apache License, Version 2.0 (the "License");
#  you may not use this file except in compliance with the License.
#  You may obtain a copy of the License at
#
#    http://www.apache.org/licenses/LICENSE-2.0
#
#  Unless required by applicable law or agreed to in writing, software
#  distributed under the License is distributed on an "AS IS" BASIS,
#  WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
#  See the License for the specific language governing permissions and
#  limitations under the License.


"""Tests for cuegui.Utils."""


import unittest

import mock

import opencue_proto.job_pb2
import opencue.wrappers.job
import opencue.wrappers.layer
import cuegui.Utils
import cuegui.Constants


@mock.patch('opencue.cuebot.Cuebot.getStub', new=mock.Mock())
class UtilsTests(unittest.TestCase):
    def test_shouldReturnJobAsIs(self):
        originalJob = opencue.wrappers.job.Job()

        returnedJob = cuegui.Utils.findJob(originalJob)

        self.assertEqual(originalJob, returnedJob)

    def test_shouldReturnNoneForString(self):
        self.assertIsNone(cuegui.Utils.findJob('arbitrary-string'))

    @mock.patch('opencue.api.getJob')
    def test_shouldSearchForJobById(self, getJobMock):
        jobId = '666f6f20-6261-7220-6261-740a616e6420'

        cuegui.Utils.findJob(jobId)

        getJobMock.assert_called_with(jobId)

    def test_shouldReturnNoneForInvalidJobName(self):
        invalidJobId = 'arbitrary$String##With*Disallowed@Characters'

        self.assertIsNone(cuegui.Utils.findJob(invalidJobId))

    @mock.patch('opencue.api.findJob')
    def test_shouldSearchForJobByName(self, findJobMock):
        jobId = 'arbitrary-job-id'
        jobName = 'show_name-and_shot.name-some$other#stuff'
        expectedJob = opencue.wrappers.job.Job(
            opencue_proto.job_pb2.Job(id=jobId, name=jobName))
        findJobMock.return_value = expectedJob

        returnedJob = cuegui.Utils.findJob(jobName)

        findJobMock.assert_called_with(jobName)
        self.assertEqual(jobId, returnedJob.id())

    @mock.patch('opencue.api.findJob', new=mock.Mock(side_effect=Exception()))
    def test_shouldSwallowExceptionAndReturnNone(self):
        jobName = 'show_name-and_shot.name-some$other#stuff'

        self.assertIsNone(cuegui.Utils.findJob(jobName))

    def test_shouldReturnResourceLimitsFromYaml(self):
        result = cuegui.Utils.getResourceConfig()

        self.assertEqual({
            'max_cores': 256,
            'max_gpu_memory': 128,
            'max_gpus': 8,
            'max_memory': 512,
            'max_proc_hour_cutoff': 30,
            'redirect_wasted_cores_threshold': 100,
        }, result)


class UtilsOutputFromFrameTests(unittest.TestCase):
    @staticmethod
    def _layerAndFrame(outputs, frameNumber=5):
        layer = mock.Mock()
        layer.getOutputPaths.return_value = outputs
        frame = mock.Mock()
        frame.number.return_value = frameNumber
        return layer, frame

    def test_shouldReturnFramePathForSequence(self):
        layer, frame = self._layerAndFrame(['/shots/out/2kdcs_lnf_exr/beauty.#.exr'])

        self.assertEqual(['/shots/out/2kdcs_lnf_exr/beauty.5.exr'],
                         cuegui.Utils.getOutputFromFrame(layer, frame))

    def test_shouldReturnPathAsIsForNonSequence(self):
        layer, frame = self._layerAndFrame(['/scratch/data/buildings/bldg.abc'])

        self.assertEqual(['/scratch/data/buildings/bldg.abc'],
                         cuegui.Utils.getOutputFromFrame(layer, frame))

    def test_shouldReturnEmptyListWithoutOutputs(self):
        layer, frame = self._layerAndFrame([])

        self.assertEqual([], cuegui.Utils.getOutputFromFrame(layer, frame))


@mock.patch('opencue.cuebot.Cuebot.getStub', new=mock.Mock())
class UtilsViewerTests(unittest.TestCase):
    def test_shouldLaunchViewerUsingEmptyPaths(self):
        # Test launching without empty paths
        self.assertIsNone(cuegui.Utils.launchViewerUsingPaths([], "test", test_mode=True))

    def test_shouldLaunchViewerUsingSimplePath(self):
        # Test launching without regexp
        cuegui.Constants.OUTPUT_VIEWERS = [{"action_text": "test",
                                            "extract_args_regex": None,
                                            "cmd_pattern": 'echo'}]
        out = cuegui.Utils.launchViewerUsingPaths(["/shots/test_show/test_shot/something/else"],
                                                  "test",
                                                  test_mode=True)
        self.assertEqual('echo /shots/test_show/test_shot/something/else', out)

    def test_shouldNotLaunchViewerUsingInvalidCombination(self):
        # Test launching with invalig regex and pattern combination
        cuegui.Constants.OUTPUT_VIEWERS = [
            {"action_text": "test",
             "extract_args_regex": r'/shots/(?P<show>\w+)/(?P<name>shot\w+)/.*',
             "cmd_pattern": 'echo show={not_a_show}, shot={shot}'}]

        out = cuegui.Utils.launchViewerUsingPaths(["/shots/test_show/test_shot/something/else"],
                                                  "test",
                                                  test_mode=True)
        self.assertIsNone(out)

    def test_shouldLaunchViewerUsingRegextAndPattern(self):
        # Test launching with valid regex and pattern
        cuegui.Constants.OUTPUT_VIEWERS = [
            {"action_text": "test",
             "extract_args_regex": r'/shots/(?P<show>\w+)/(?P<shot>\w+)/.*',
             "cmd_pattern": 'echo show={show}, shot={shot}'}]

        out = cuegui.Utils.launchViewerUsingPaths(["/shots/test_show/test_shot/something/else"],
                                                  "test",
                                                  test_mode=True)
        self.assertEqual('echo show=test_show, shot=test_shot', out)

    def test_shouldLaunchViewerUsingStereoPaths(self):
        # Test launching with stereo output
        cuegui.Constants.OUTPUT_VIEWERS = [{"action_text": "test",
                                            "extract_args_regex": None,
                                            "cmd_pattern": 'echo',
                                            "stereo_modifiers": '_lf_,_rt_'}]

        out = cuegui.Utils.launchViewerUsingPaths(["/test/something_lf_something",
                                                   "/test/something_rt_something"],
                                                  "test",
                                                   test_mode=True)
        self.assertEqual('echo /test/something_lf_something', out)

    def test_shouldLaunchViewerUsingMultiplePaths(self):
        # Test launching multiple outputs
        cuegui.Constants.OUTPUT_VIEWERS = [{"action_text": "test",
                                            "extract_args_regex": None,
                                            "cmd_pattern": 'echo'}]

        out = cuegui.Utils.launchViewerUsingPaths(["/test/something_1", "/test/something_2"],
                                                  "test",
                                                  test_mode=True)
        self.assertEqual('echo /test/something_1 /test/something_2', out)

    @staticmethod
    def _job(state=opencue_proto.job_pb2.PENDING, **stats):
        return opencue.wrappers.job.Job(opencue_proto.job_pb2.Job(
            name='job-name', state=state,
            job_stats=opencue_proto.job_pb2.JobStats(**stats)))

    def test_shouldReportCompletedJob(self):
        self.assertTrue(cuegui.Utils.isJobCompleted(self._job(succeeded_frames=10)))
        self.assertTrue(
            cuegui.Utils.isJobCompleted(self._job(succeeded_frames=8, eaten_frames=2)))

    def test_shouldReportJobWithOpenFramesAsIncomplete(self):
        for open_state in ('waiting_frames', 'running_frames', 'dead_frames', 'depend_frames'):
            self.assertFalse(
                cuegui.Utils.isJobCompleted(self._job(succeeded_frames=9, **{open_state: 1})),
                '%s should keep the job incomplete' % open_state)

    def test_shouldReportFinishedJobAsIncomplete(self):
        # A job that already left the cue has nothing left to shut down.
        self.assertFalse(cuegui.Utils.isJobCompleted(
            self._job(state=opencue_proto.job_pb2.FINISHED, succeeded_frames=10)))

    def test_shouldReportNonJobAsIncomplete(self):
        self.assertFalse(cuegui.Utils.isJobCompleted(opencue.wrappers.layer.Layer()))

    def test_shouldCountCompletedJobs(self):
        self.assertTrue(
            cuegui.Utils.countJobTypes([self._job(running_frames=1),
                                        self._job(succeeded_frames=10)])['completed'])
        self.assertFalse(
            cuegui.Utils.countJobTypes([self._job(running_frames=1)])['completed'])


@mock.patch('opencue.cuebot.Cuebot.getStub', new=mock.Mock())
class UtilsUnsuccessfulFramesTests(unittest.TestCase):
    @staticmethod
    def _job(state=opencue_proto.job_pb2.PENDING, **stats):
        return opencue.wrappers.job.Job(opencue_proto.job_pb2.Job(
            name='job-name', state=state,
            job_stats=opencue_proto.job_pb2.JobStats(**stats)))

    def test_shouldReportUnsuccessfulFrames(self):
        self.assertTrue(cuegui.Utils.hasUnsuccessfulFrames(self._job(dead_frames=1)))
        self.assertTrue(cuegui.Utils.hasUnsuccessfulFrames(self._job(eaten_frames=1)))
        self.assertFalse(cuegui.Utils.hasUnsuccessfulFrames(
            self._job(succeeded_frames=9, running_frames=1)))

    def test_shouldReportUnsuccessfulFramesOfNestedJob(self):
        nestedJob = opencue.wrappers.job.NestedJob(opencue_proto.job_pb2.NestedJob(
            stats=opencue_proto.job_pb2.JobStats(eaten_frames=1)))

        self.assertTrue(cuegui.Utils.hasUnsuccessfulFrames(nestedJob))

    def test_shouldReportUnsuccessfulFramesOfLayer(self):
        def layer(**stats):
            return opencue.wrappers.layer.Layer(opencue_proto.job_pb2.Layer(
                layer_stats=opencue_proto.job_pb2.LayerStats(**stats)))

        self.assertTrue(cuegui.Utils.hasUnsuccessfulFrames(layer(dead_frames=1)))
        self.assertTrue(cuegui.Utils.hasUnsuccessfulFrames(layer(eaten_frames=1)))
        self.assertFalse(cuegui.Utils.hasUnsuccessfulFrames(layer(succeeded_frames=1)))

    @mock.patch('cuegui.Constants.FINISHED_JOBS_READONLY_FRAME', new=True)
    def test_shouldReportFinishedJobReadonly(self):
        self.assertTrue(cuegui.Utils.isFinishedJobReadonly(
            self._job(state=opencue_proto.job_pb2.FINISHED)))
        self.assertFalse(cuegui.Utils.isFinishedJobReadonly(
            self._job(state=opencue_proto.job_pb2.PENDING)))

    @mock.patch('cuegui.Constants.FINISHED_JOBS_READONLY_FRAME', new=False)
    def test_shouldReportFinishedJobEditableWhenConfigAllows(self):
        self.assertFalse(cuegui.Utils.isFinishedJobReadonly(
            self._job(state=opencue_proto.job_pb2.FINISHED)))

    @mock.patch('cuegui.Constants.FINISHED_JOBS_READONLY_FRAME', new=True)
    def test_shouldCountJobsWithUnsuccessfulFrames(self):
        finishedJob = self._job(state=opencue_proto.job_pb2.FINISHED,
                                succeeded_frames=9, eaten_frames=1)
        pendingJob = self._job(eaten_frames=1, running_frames=1)

        jobTypes = cuegui.Utils.countJobTypes([finishedJob])
        self.assertTrue(jobTypes['hasUnsuccessful'])
        self.assertFalse(jobTypes['canRetryUnsuccessful'])
        self.assertFalse(jobTypes['hasDead'])

        jobTypes = cuegui.Utils.countJobTypes([finishedJob, pendingJob])
        self.assertTrue(jobTypes['hasUnsuccessful'])
        self.assertTrue(jobTypes['canRetryUnsuccessful'])

        jobTypes = cuegui.Utils.countJobTypes([self._job(succeeded_frames=10)])
        self.assertFalse(jobTypes['hasUnsuccessful'])
        self.assertFalse(jobTypes['canRetryUnsuccessful'])


if __name__ == '__main__':
    unittest.main()
