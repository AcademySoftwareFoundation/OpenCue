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

import threading
import unittest

import mock
import qtpy.QtCore
import qtpy.QtWidgets

import opencue_proto.job_pb2
import opencue.wrappers.job

import cuegui.JobMonitorTree
import cuegui.Style
import cuegui.Utils

from . import test_utils


def _job(name):
    return opencue.wrappers.job.Job(opencue_proto.job_pb2.Job(id='id-' + name, name=name))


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

    def test_addJobKeepsTheLatestDependentsWhenAnEarlierLookupEndsLast(self):
        # The worker's autoload and the GUI thread can add the same job at once.
        tree = self.jobMonitorTree
        tree.setGroupBy('Dependent')
        parent, b, c = _job('parent'), _job('b'), _job('c')
        earlierStarted, releaseEarlier = threading.Event(), threading.Event()

        def lookUp(jobs, active_only=True):  # pylint: disable=unused-argument
            if threading.current_thread() is threading.main_thread():
                return [b, c]
            earlierStarted.set()
            releaseEarlier.wait(5)
            return [c]

        menuActions = tree._JobMonitorTree__menuActions  # pylint: disable=protected-access
        with mock.patch.object(menuActions.jobs(), 'getRecursiveDependentJobs',
                               side_effect=lookUp):
            earlier = threading.Thread(target=tree.addJob, args=(parent,))
            earlier.start()
            self.assertTrue(earlierStarted.wait(5))
            tree.addJob(parent)
            releaseEarlier.set()
            earlier.join(5)

        dependents = tree._JobMonitorTree__dependentJobs  # pylint: disable=protected-access
        self.assertEqual([b, c], dependents[cuegui.Utils.getObjectKey(parent)])

    def test_addJobStillMonitorsTheJobWhenItsDependentsCannotBeLookedUp(self):
        tree = self.jobMonitorTree
        tree.setGroupBy('Dependent')
        job = _job('parent')

        menuActions = tree._JobMonitorTree__menuActions  # pylint: disable=protected-access
        with mock.patch.object(menuActions.jobs(), 'getRecursiveDependentJobs',
                               side_effect=Exception('Job dependent not found')):
            with self.assertRaises(Exception):
                tree.addJob(job)

        self.assertIn(cuegui.Utils.getObjectKey(job),
                      tree._JobMonitorTree__load)  # pylint: disable=protected-access


if __name__ == '__main__':
    unittest.main()
