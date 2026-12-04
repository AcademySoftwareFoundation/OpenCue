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


"""Tests for cuegui.LayerMonitorTree."""


import unittest

import mock
import qtpy.QtCore
import qtpy.QtWidgets

import opencue_proto.job_pb2
import opencue.wrappers.job
import opencue.wrappers.layer

import cuegui.LayerMonitorTree
import cuegui.Style

from . import test_utils


def _layer(min_memory, booked_memory, auto_memory):
    return opencue.wrappers.layer.Layer(
        opencue_proto.job_pb2.Layer(
            min_memory=min_memory, booked_memory=booked_memory,
            memory_optimizer_enabled=auto_memory))


@mock.patch('opencue.cuebot.Cuebot.getStub', new=mock.Mock())
class LayerMemoryColumnTests(unittest.TestCase):

    def test__auto_memory_shows_the_booked_size(self):
        layer = _layer(16777216, 6291456, True)
        self.assertEqual('6.0G (auto)', cuegui.LayerMonitorTree.layerMemoryText(layer))
        self.assertEqual(6291456, cuegui.LayerMonitorTree.layerMemoryKb(layer))

    def test__unsized_layer_shows_the_ask(self):
        layer = _layer(16777216, 0, True)
        self.assertEqual('16.0G', cuegui.LayerMonitorTree.layerMemoryText(layer))

    def test__pinned_layer_shows_the_ask(self):
        layer = _layer(8388608, 8388608, False)
        self.assertEqual('8.0G', cuegui.LayerMonitorTree.layerMemoryText(layer))
        self.assertEqual(8388608, cuegui.LayerMonitorTree.layerMemoryKb(layer))


@mock.patch('cuegui.Constants.OUTPUT_VIEWERS', new=[])
@mock.patch('opencue.cuebot.Cuebot.getStub', new=mock.Mock())
class LayerMonitorTreeMenuTests(unittest.TestCase):

    @mock.patch('opencue.cuebot.Cuebot.getStub', new=mock.Mock())
    def setUp(self):
        app = test_utils.createApplication()
        app.settings = qtpy.QtCore.QSettings()
        cuegui.Style.init()
        self.parentWidget = qtpy.QtWidgets.QWidget()
        self.layerMonitorTree = cuegui.LayerMonitorTree.LayerMonitorTree(self.parentWidget)
        self.job = opencue.wrappers.job.Job(opencue_proto.job_pb2.Job(id='foo'))
        self.layerMonitorTree.setJob(self.job)
        with mock.patch.object(self.job, 'getLayers', return_value=[]):
            self.layerMonitorTree.tick()

    def __menuOnRightClick(self, *layerStats):
        """Opens the context menu on layers with the given stats and returns its actions by
        text."""
        layers = [opencue.wrappers.layer.Layer(opencue_proto.job_pb2.Layer(
            name='layer%d' % i, layer_stats=opencue_proto.job_pb2.LayerStats(**stats)))
            for i, stats in enumerate(layerStats)]
        shownMenus = []

        class RecordingMenu(qtpy.QtWidgets.QMenu):  # pylint: disable=too-few-public-methods
            """Records the menu instead of showing it."""
            def exec_(self, *_):  # pylint: disable=arguments-differ
                shownMenus.append(self)

        with mock.patch('qtpy.QtWidgets.QMenu', new=RecordingMenu), \
                mock.patch.object(self.layerMonitorTree, 'selectedObjects', return_value=layers):
            self.layerMonitorTree.contextMenuEvent(mock.Mock())
        return {action.text(): action for action in shownMenus[-1].actions()}

    @mock.patch('opencue.api.getJob')
    def test_rightClickLayerWithEatenFrames(self, getJobMock):
        actions = self.__menuOnRightClick({'eaten_frames': 1})

        self.assertTrue(actions['Retry unsuccessful frames'].isEnabled())
        self.assertNotIn('Retry dead frames', actions)
        getJobMock.assert_not_called()

    def test_rightClickLayerWithDeadFrames(self):
        actions = self.__menuOnRightClick({'succeeded_frames': 1}, {'dead_frames': 1})

        self.assertTrue(actions['Retry unsuccessful frames'].isEnabled())
        self.assertTrue(actions['Retry dead frames'].isEnabled())

    def test_rightClickLayerWithNothingToRetry(self):
        actions = self.__menuOnRightClick({'succeeded_frames': 1})

        self.assertNotIn('Retry unsuccessful frames', actions)
        self.assertNotIn('Retry dead frames', actions)

    @mock.patch('cuegui.Constants.FINISHED_JOBS_READONLY_LAYER', new=True)
    def test_rightClickFinishedJobIsReadonly(self):
        # The frame view writes the job state it polls onto the shared job.
        self.job.data.state = opencue_proto.job_pb2.FINISHED

        actions = self.__menuOnRightClick({'eaten_frames': 1}, {'dead_frames': 1})

        self.assertFalse(actions['Retry unsuccessful frames'].isEnabled())
        self.assertFalse(actions['Retry dead frames'].isEnabled())

    @mock.patch('cuegui.Constants.FINISHED_JOBS_READONLY_LAYER', new=False)
    def test_rightClickFinishedJobCanRetryWhenConfigAllows(self):
        self.job.data.state = opencue_proto.job_pb2.FINISHED

        actions = self.__menuOnRightClick({'eaten_frames': 1})

        self.assertTrue(actions['Retry unsuccessful frames'].isEnabled())


@mock.patch('opencue.cuebot.Cuebot.getStub', new=mock.Mock())
class LayerMonitorTreeTests(unittest.TestCase):

    @mock.patch('opencue.cuebot.Cuebot.getStub', new=mock.Mock())
    def setUp(self):
        app = test_utils.createApplication()
        app.settings = qtpy.QtCore.QSettings()
        cuegui.Style.init()
        self.parentWidget = qtpy.QtWidgets.QWidget()
        self.layerMonitorTree = cuegui.LayerMonitorTree.LayerMonitorTree(self.parentWidget)

    def test_slotsColumn(self):
        header = self.layerMonitorTree.headerItem()
        headers = [header.text(col) for col in range(self.layerMonitorTree.columnCount())]
        columns = (headers.index('Cores'), headers.index('Slots'))
        self.assertEqual(columns[0] + 1, columns[1])

        # A layer books either slots or cores; the other column shows '-'.
        layers = {}
        for name, slots_required, min_cores, cells in (
                ('slot', 2, 1, ['-', 2]), ('cores', 0, 2, ['2.00', '-']),
                ('all_cores', 0, -1, ['ALL (-1.00)', '-'])):
            layer = opencue.wrappers.layer.Layer(opencue_proto.job_pb2.Layer(
                name=name, slots_required=slots_required, min_cores=min_cores))
            layers[name] = cuegui.LayerMonitorTree.LayerWidgetItem(layer, self.layerMonitorTree)
            self.assertEqual(cells, [layers[name].data(col, qtpy.QtCore.Qt.DisplayRole)
                                     for col in columns])

        # Slot layers sort ahead of the layers that book cores, even ALL minus some.
        self.layerMonitorTree.sortByColumn(columns[0], qtpy.QtCore.Qt.AscendingOrder)
        self.assertLess(layers['slot'], layers['all_cores'])
        self.assertLess(layers['all_cores'], layers['cores'])


if __name__ == '__main__':
    unittest.main()
