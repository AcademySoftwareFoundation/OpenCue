#  Copyright Contributors to the OpenCue Project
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


"""Tests for cuegui.JobMonitorTree: no lock held across a cuebot call."""


from __future__ import absolute_import
from __future__ import division
from __future__ import print_function

import unittest

import mock
import qtpy.QtCore
import qtpy.QtWidgets

import opencue_proto.job_pb2
import opencue.wrappers.job

import cuegui.JobMonitorTree
import cuegui.Style

from . import test_utils


class JobMonitorTreeLockTests(unittest.TestCase):

    def setUp(self):
        # Started here so it also covers construction and cleanup; a class decorator
        # patches only the test methods.
        getStub = mock.patch('opencue.cuebot.Cuebot.getStub')
        getStub.start()
        self.addCleanup(getStub.stop)
        app = test_utils.createApplication()
        app.settings = qtpy.QtCore.QSettings()
        cuegui.Style.init()
        self.parentWidget = qtpy.QtWidgets.QWidget()
        self.jobMonitorTree = cuegui.JobMonitorTree.JobMonitorTree(self.parentWidget)
        # Deleted now, ticks timer included: left alive with the job it was given, it
        # refreshes during later tests through the real cuebot stub.
        self.addCleanup(self.__destroy)  # runs before getStub.stop

    def __destroy(self):
        self.parentWidget.deleteLater()
        qtpy.QtCore.QCoreApplication.sendPostedEvents(None, qtpy.QtCore.QEvent.DeferredDelete)

    def test_addJobLooksUpDependentsWithoutHoldingTicksLock(self):
        # The lookup is many cuebot calls; ticksLock must not be held across them.
        tree = self.jobMonitorTree
        tree.setGroupBy('Dependent')
        lockFreeDuringLookup = []

        def lookUp(jobs, active_only=True):  # pylint: disable=unused-argument
            free = tree.ticksLock.tryLock()
            if free:
                tree.ticksLock.unlock()
            lockFreeDuringLookup.append(free)
            return []

        menuActions = tree._JobMonitorTree__menuActions  # pylint: disable=protected-access
        job = opencue.wrappers.job.Job(
            opencue_proto.job_pb2.Job(id='job-1', name='show-shot-user_job'))
        with mock.patch.object(menuActions.jobs(), 'getRecursiveDependentJobs',
                               side_effect=lookUp):
            tree.addJob(job)

        self.assertEqual([True], lockFreeDuringLookup)


if __name__ == '__main__':
    unittest.main()
