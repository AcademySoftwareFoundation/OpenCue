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


"""Tests for cuegui.SubscriptionGraphWidget: no cuebot call while painting or under a lock."""


from __future__ import absolute_import
from __future__ import division
from __future__ import print_function

import unittest

import mock
import qtpy.QtCore
import qtpy.QtWidgets

import opencue_proto.facility_pb2
import opencue_proto.show_pb2
import opencue_proto.subscription_pb2
import opencue.wrappers.allocation
import opencue.wrappers.show
import opencue.wrappers.subscription

import cuegui.Style
import cuegui.SubscriptionGraphWidget
import cuegui.ThreadPool

from . import test_utils


def _sub(alloc):
    return opencue.wrappers.subscription.Subscription(
        opencue_proto.subscription_pb2.Subscription(
            id='sub-' + alloc, allocation_name=alloc, size=100, burst=200))


def _alloc(name):
    return opencue.wrappers.allocation.Allocation(
        opencue_proto.facility_pb2.Allocation(id='id-' + name, name=name))


def _show(name):
    return opencue.wrappers.show.Show(opencue_proto.show_pb2.Show(id='id-' + name, name=name))


def _destroy(widget):
    """Deletes the widget and its children, timers included, now: left alive, their timers
    fire during later tests and reach the real cuebot stub."""
    widget.deleteLater()
    qtpy.QtCore.QCoreApplication.sendPostedEvents(None, qtpy.QtCore.QEvent.DeferredDelete)


class SubGraphTreeWidgetTests(unittest.TestCase):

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
        self.tree = cuegui.SubscriptionGraphWidget.SubGraphTreeWidget(self.parentWidget)
        self.addCleanup(_destroy, self.parentWidget)  # runs before getStub.stop

    def __setShowWithoutRefresh(self, show):
        with mock.patch.object(self.tree, '_update'):
            self.tree.setShow(show)

    @mock.patch('opencue.api.findAllocation')
    def test_bookingBarReadsTheFetchedAllocationWithoutCallingTheCuebot(self, findAllocation):
        self.tree._processUpdate(  # pylint: disable=protected-access
            None, (None, mock.Mock(), [_sub('alloc1')], {'alloc1': _alloc('alloc1')}))
        item = self.tree.topLevelItem(0)

        alloc = item.data(1, qtpy.QtCore.Qt.DisplayRole)

        self.assertEqual('alloc1', alloc.name())
        findAllocation.assert_not_called()

    @mock.patch('opencue.api.findAllocation', side_effect=_alloc)
    def test_getUpdateHoldsNoLockAcrossCuebotCalls(self, findAllocation):
        lockFree = []

        def getSubscriptions():
            free = self.tree._itemsLock.tryLockForWrite()  # pylint: disable=protected-access
            if free:
                self.tree._itemsLock.unlock()  # pylint: disable=protected-access
            lockFree.append(free)
            return [_sub('alloc1'), _sub('alloc1'), _sub('alloc2')]

        show = mock.Mock(getSubscriptions=getSubscriptions)
        self.__setShowWithoutRefresh(show)

        requested, fetched, subs, allocations = \
            self.tree._getUpdate()  # pylint: disable=protected-access

        self.assertEqual([True], lockFree)
        self.assertIs(show, requested)
        self.assertIs(show, fetched)
        self.assertEqual(3, len(subs))
        self.assertEqual({'alloc1', 'alloc2'}, set(allocations))
        self.assertEqual(2, findAllocation.call_count)  # once per allocation

    @mock.patch('opencue.api.findShow')
    def test_setShowByNameLooksTheShowUpOffTheGuiThread(self, findShow):
        with mock.patch.object(self.tree, '_update') as update:
            self.tree.setShow('show01')

        findShow.assert_not_called()
        update.assert_called_once_with()

    def test_getShowIsNoneUntilTheNameIsResolved(self):
        name = 'show01'
        self.__setShowWithoutRefresh(name)

        self.assertIsNone(self.tree.getShow())

        show = _show(name)
        self.tree._processUpdate(None, (name, show, [], {}))  # pylint: disable=protected-access

        self.assertIs(show, self.tree.getShow())

    @mock.patch('cuegui.CreatorDialog.SubscriptionCreatorDialog')
    def test_newSubscriptionDialogGetsAShowNeverAName(self, dialog):
        # The dialog reads show.data.name: given the unresolved name it failed.
        name = 'show01'
        self.__setShowWithoutRefresh(name)
        self.tree.createSubscription()
        show = _show(name)
        self.tree._processUpdate(None, (name, show, [], {}))  # pylint: disable=protected-access
        self.tree.createSubscription()

        self.assertEqual([mock.call(show=None), mock.call(show=show)], dialog.call_args_list)

    def test_updateFromAnEarlierShowIsDropped(self):
        self.__setShowWithoutRefresh('show02')
        self.tree._processUpdate(  # pylint: disable=protected-access
            None, ('show01', mock.Mock(), [_sub('alloc1')], {}))

        self.assertEqual(0, self.tree.topLevelItemCount())

    def test_refreshesOfTwoGraphsAreBothQueued(self):
        # The panel refreshes one graph per allocation: none may be dropped as a
        # duplicate of another.
        app = test_utils.createApplication()
        app.threadpool = cuegui.ThreadPool.ThreadPool(0)  # queues, runs nothing
        self.addCleanup(setattr, app, 'threadpool', None)
        other = cuegui.SubscriptionGraphWidget.SubGraphTreeWidget(self.parentWidget)

        self.tree._update()  # pylint: disable=protected-access
        other._update()  # pylint: disable=protected-access

        self.assertEqual(2, len(app.threadpool._q_queue))  # pylint: disable=protected-access


if __name__ == '__main__':
    unittest.main()
