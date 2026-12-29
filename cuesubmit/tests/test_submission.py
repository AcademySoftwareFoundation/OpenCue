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


"""Tests for cuesubmit.Submission"""


from __future__ import print_function
from __future__ import division
from __future__ import absolute_import

import contextlib
import unittest

import mock

import outline.depend

import cuesubmit.Constants
import cuesubmit.JobTypes
import cuesubmit.Layer
import cuesubmit.Submission


MAYA_LAYER_DATA = {
    'name': 'arbitraryMayaLayer_name',
    'layerType': cuesubmit.JobTypes.JobTypes.MAYA,
    'cmd': {'camera': 'renderCam', 'mayaFile': '/path/to/scene.ma'},
    'layerRange': '1-5',
    'cores': '6',
    'services': ['maya', 'foo'],
}

NUKE_LAYER_DATA = {
    'name': 'arbitraryNukeLayer_name',
    'layerType': cuesubmit.JobTypes.JobTypes.NUKE,
    'cmd': {'writeNodes': 'Write1,Write2', 'nukeFile': '/path/to/script.nk'},
    'layerRange': '17-124',
    'cores': '1',
    'services': ['nuke'],
}

BLENDER_MULTI_LAYER_DATA = {
    'name': 'arbitraryBlenderLayer_name',
    'layerType': cuesubmit.JobTypes.JobTypes.BLENDER,
    'cmd': {'outputPath': '/path/to/output',
            'blenderFile': '/path/to/scene.blend',
            'outputFormat': 'PNG'},
    'layerRange': '3-9',
    'cores': '2',
    'services': ['blender']
}

BLENDER_SINGLE_LAYER_DATA = {
    'name': 'arbitraryBlenderLayer_name',
    'layerType': cuesubmit.JobTypes.JobTypes.BLENDER,
    'cmd': {'outputPath': '/path/to/output',
            'blenderFile': '/path/to/scene.blend',
            'outputFormat': 'PNG'},
    'cores': '2',
    'services': ['blender']
}

SHELL_LAYER_DATA = {
    'name': 'arbitraryShellLayer_name',
    'layerType': cuesubmit.JobTypes.JobTypes.SHELL,
    'cmd': {'commandTextBox': 'echo #IFRAME#'},
    'layerRange': '6-10',
    'cores': '1',
    'services': ['shell'],
    'dependType': cuesubmit.Layer.DependType.Frame,
}

# Issue #2077: with CUESUBMIT_CONFIG_FILE set, the built-in types are also
# listed in FROM_CONFIG_FILE, but the plugin submitters (CueNukeSubmit,
# CueMayaSubmit) keep their built-in settings widgets, which emit plain string
# command keys instead of the dynamic widgets' 3-tuples.
CONFIG_FILE_LAYER_TYPES = ['Shell', 'Maya', 'Blender', 'Nuke']

# 'configured-nuke' differs from the built-in 'nuke' on purpose, so tests can
# tell which builder produced the command.
CONFIG_RENDER_CMDS = {
    'Nuke': {'command': 'configured-nuke', 'services': ['nuke']},
}

# What DynamicSettingsWidget.getCommandData() produces for a config-driven
# Nuke type: keys are (flag, isPath, isMandatory) 3-tuples.
NUKE_DYNAMIC_LAYER_DATA = {
    'name': 'arbitraryNukeLayer_name',
    'layerType': cuesubmit.JobTypes.JobTypes.NUKE,
    'cmd': {
        ('-X', False, True): 'Write1',
        ('-F', False, False): '#FRAME_START#-#FRAME_END#',
        ('-x', True, True): '/path/to/script.nk',
    },
    'layerRange': '17-124',
    'cores': '1',
    'services': ['nuke'],
}

# 'cam' is exactly 3 characters, so it would unpack into a 3-tuple without
# erroring; with a config file loaded these keys must never reach
# buildDynamicCmd (issue #2077).
SHORT_STRING_KEY_LAYER_DATA = {
    'name': 'arbitraryNukeLayer_name',
    'layerType': cuesubmit.JobTypes.JobTypes.NUKE,
    'cmd': {'cam': 'x', 'nukeFile': '/path/to/script.nk'},
    'layerRange': '17-124',
    'cores': '1',
    'services': ['nuke'],
}


@contextlib.contextmanager
def configFileLoaded():
    """Simulate an active CUESUBMIT_CONFIG_FILE (issue #2077).

    Constants.RENDER_CMDS and JobTypes.FROM_CONFIG_FILE are read at import
    time, so the config-loaded state is simulated by patching them directly.
    """
    with mock.patch.object(cuesubmit.JobTypes.JobTypes, 'FROM_CONFIG_FILE',
                           list(CONFIG_FILE_LAYER_TYPES)), \
            mock.patch.dict(cuesubmit.Constants.RENDER_CMDS, CONFIG_RENDER_CMDS):
        yield


@mock.patch('outline.cuerun.launch')
class SubmissionTests(unittest.TestCase):

    def testSubmitMayaJob(self, launchMock):
        cuesubmit.Submission.submitJob({
            'name': 'arbitrary-maya-job',
            'shot': 'arbitrary-shot-name',
            'show': 'arbitrary-show-name',
            'username': 'arbitrary-user',
            'layers': [cuesubmit.Layer.LayerData.buildFactory(**MAYA_LAYER_DATA)],
        })

        ol = launchMock.call_args[0][0]
        self.assertEqual(1, len(ol.get_layers()))
        layer = ol.get_layer(MAYA_LAYER_DATA['name'])
        self.assertEqual(MAYA_LAYER_DATA['name'], layer.get_name())
        self.assertEqual(
            [
                'Render', '-r', 'file', '-s', '#FRAME_START#', '-e', '#FRAME_END#', '-cam',
                MAYA_LAYER_DATA['cmd']['camera'], MAYA_LAYER_DATA['cmd']['mayaFile']
            ],
            layer.get_arg('command')
        )
        self.assertEqual(MAYA_LAYER_DATA['layerRange'], layer.get_frame_range())
        self.assertEqual('maya', layer.get_service())

    def testSubmitNukeJob(self, launchMock):
        cuesubmit.Submission.submitJob({
            'name': 'arbitrary-nuke-job',
            'shot': 'arbitrary-shot-name',
            'show': 'arbitrary-show-name',
            'username': 'arbitrary-user',
            'layers': [cuesubmit.Layer.LayerData.buildFactory(**NUKE_LAYER_DATA)],
        })

        ol = launchMock.call_args[0][0]
        self.assertEqual(1, len(ol.get_layers()))
        layer = ol.get_layer(NUKE_LAYER_DATA['name'])
        self.assertEqual(NUKE_LAYER_DATA['name'], layer.get_name())
        self.assertEqual(
            [
                'nuke', '-F', '#IFRAME#', '-X', NUKE_LAYER_DATA['cmd']['writeNodes'],
                '-x', NUKE_LAYER_DATA['cmd']['nukeFile']
            ],
            layer.get_arg('command')
        )
        self.assertEqual(NUKE_LAYER_DATA['layerRange'], layer.get_frame_range())
        self.assertEqual('nuke', layer.get_service())

    def testSubmitSingleFrameBlenderJob(self, launchMock):
        cuesubmit.Submission.submitJob({
            'name': 'arbitrary-blender-job',
            'shot': 'arbitrary-shot-name',
            'show': 'arbitrary-show-name',
            'username': 'arbitrary-user',
            'layers': [cuesubmit.Layer.LayerData.buildFactory(**BLENDER_SINGLE_LAYER_DATA)],
        })

        ol = launchMock.call_args[0][0]
        self.assertEqual(1, len(ol.get_layers()))
        layer = ol.get_layer(BLENDER_SINGLE_LAYER_DATA['name'])
        self.assertEqual(BLENDER_SINGLE_LAYER_DATA['name'], layer.get_name())
        self.assertEqual(
            [
                'blender', '-b', '-noaudio', BLENDER_SINGLE_LAYER_DATA['cmd']['blenderFile'],
                '-o', BLENDER_SINGLE_LAYER_DATA['cmd']['outputPath'],
                '-F', BLENDER_SINGLE_LAYER_DATA['cmd']['outputFormat'],
                '-f', '#IFRAME#'
            ],
            layer.get_arg('command')
        )
        self.assertEqual('blender', layer.get_service())

    def testSubmitMultiFrameBlenderJob(self, launchMock):
        cuesubmit.Submission.submitJob({
            'name': 'arbitrary-blender-job',
            'shot': 'arbitrary-shot-name',
            'show': 'arbitrary-show-name',
            'username': 'arbitrary-user',
            'layers': [cuesubmit.Layer.LayerData.buildFactory(**BLENDER_MULTI_LAYER_DATA)],
        })

        ol = launchMock.call_args[0][0]
        self.assertEqual(1, len(ol.get_layers()))
        layer = ol.get_layer(BLENDER_MULTI_LAYER_DATA['name'])
        self.assertEqual(BLENDER_MULTI_LAYER_DATA['name'], layer.get_name())
        self.assertEqual(
            [
                'blender', '-b', '-noaudio', BLENDER_MULTI_LAYER_DATA['cmd']['blenderFile'],
                '-o', BLENDER_MULTI_LAYER_DATA['cmd']['outputPath'],
                '-F', BLENDER_MULTI_LAYER_DATA['cmd']['outputFormat'],
                '-s', '#FRAME_START#', '-e', '#FRAME_END#', '-a'
            ],
            layer.get_arg('command')
        )
        self.assertEqual(BLENDER_MULTI_LAYER_DATA['layerRange'], layer.get_frame_range())
        self.assertEqual('blender', layer.get_service())

    def testSubmitMayaAndShellJob(self, launchMock):
        cuesubmit.Submission.submitJob({
            'name': 'arbitrary-maya-shell-job',
            'shot': 'arbitrary-shot-name',
            'show': 'arbitrary-show-name',
            'username': 'arbitrary-user',
            'layers': [
                cuesubmit.Layer.LayerData.buildFactory(**MAYA_LAYER_DATA),
                cuesubmit.Layer.LayerData.buildFactory(**SHELL_LAYER_DATA)
            ],
        })

        ol = launchMock.call_args[0][0]
        self.assertEqual(2, len(ol.get_layers()))

        mayaLayer = ol.get_layer(MAYA_LAYER_DATA['name'])
        self.assertEqual(MAYA_LAYER_DATA['name'], mayaLayer.get_name())
        self.assertEqual(
            [
                'Render', '-r', 'file', '-s', '#FRAME_START#', '-e', '#FRAME_END#', '-cam',
                MAYA_LAYER_DATA['cmd']['camera'], MAYA_LAYER_DATA['cmd']['mayaFile']
            ],
            mayaLayer.get_arg('command')
        )
        self.assertEqual(MAYA_LAYER_DATA['layerRange'], mayaLayer.get_frame_range())
        self.assertEqual('maya', mayaLayer.get_service())

        shellLayer = ol.get_layer(SHELL_LAYER_DATA['name'])
        self.assertEqual(SHELL_LAYER_DATA['name'], shellLayer.get_name())
        self.assertEqual(['echo', '#IFRAME#'], shellLayer.get_arg('command'))
        self.assertEqual(SHELL_LAYER_DATA['layerRange'], shellLayer.get_frame_range())
        self.assertEqual('shell', shellLayer.get_service())
        self.assertEqual(1, len(shellLayer.get_depends()))

        depend = shellLayer.get_depends()[0]
        self.assertEqual(mayaLayer, depend.get_depend_on_layer())
        self.assertEqual(shellLayer, depend.get_dependant_layer())
        self.assertEqual(outline.depend.DependType.FrameByFrame, depend.get_type())

    def testSubmitJobWithFacility(self, launchMock):
        cuesubmit.Submission.submitJob({
            'name': 'job-with-facility',
            'shot': 'arbitrary-shot-name',
            'show': 'arbitrary-show-name',
            'username': 'arbitrary-user',
            'layers': [cuesubmit.Layer.LayerData.buildFactory(**NUKE_LAYER_DATA)],
            'facility': 'my-facility'
        })

        ol = launchMock.call_args[0][0]
        facility = ol.get_facility()
        self.assertEqual('my-facility', facility)

    def testSubmitJobWithoutFacility(self, launchMock):
        cuesubmit.Submission.submitJob({
            'name': 'job-with-facility',
            'shot': 'arbitrary-shot-name',
            'show': 'arbitrary-show-name',
            'username': 'arbitrary-user',
            'layers': [cuesubmit.Layer.LayerData.buildFactory(**NUKE_LAYER_DATA)]
        })

        ol = launchMock.call_args[0][0]
        self.assertIsNone(ol.get_facility())


class BuildLayerCommandConfigFileTests(unittest.TestCase):
    """buildLayerCommand behavior with a CUESUBMIT_CONFIG_FILE active (issue #2077)."""

    @mock.patch('outline.cuerun.launch')
    def testSubmitNukeJobWithConfigFile(self, launchMock):
        with configFileLoaded():
            cuesubmit.Submission.submitJob({
                'name': 'arbitrary-nuke-job',
                'shot': 'arbitrary-shot-name',
                'show': 'arbitrary-show-name',
                'username': 'arbitrary-user',
                'layers': [cuesubmit.Layer.LayerData.buildFactory(**NUKE_LAYER_DATA)],
            })

        ol = launchMock.call_args[0][0]
        layer = ol.get_layer(NUKE_LAYER_DATA['name'])
        self.assertEqual(
            [
                'nuke', '-F', '#IFRAME#', '-X', NUKE_LAYER_DATA['cmd']['writeNodes'],
                '-x', NUKE_LAYER_DATA['cmd']['nukeFile']
            ],
            layer.get_arg('command')
        )

    def testNukeStringKeysWithConfigSilent(self):
        # Startup path: CueSubmitWidget builds the preview with silent=True.
        with configFileLoaded():
            command = cuesubmit.Submission.buildLayerCommand(
                cuesubmit.Layer.LayerData.buildFactory(**NUKE_LAYER_DATA), silent=True)
        self.assertEqual('nuke -F #IFRAME# -X Write1,Write2 -x /path/to/script.nk', command)

    def testNukeStringKeysWithConfigStrict(self):
        # Submit path: submitJob builds the command with silent=False.
        with configFileLoaded():
            command = cuesubmit.Submission.buildLayerCommand(
                cuesubmit.Layer.LayerData.buildFactory(**NUKE_LAYER_DATA), silent=False)
        self.assertEqual('nuke -F #IFRAME# -X Write1,Write2 -x /path/to/script.nk', command)

    def testMayaStringKeysWithConfigSilent(self):
        with configFileLoaded():
            command = cuesubmit.Submission.buildLayerCommand(
                cuesubmit.Layer.LayerData.buildFactory(**MAYA_LAYER_DATA), silent=True)
        self.assertEqual(
            'Render -r file -s #FRAME_START# -e #FRAME_END# -cam renderCam /path/to/scene.ma',
            command)

    def testMayaStringKeysWithConfigStrict(self):
        with configFileLoaded():
            command = cuesubmit.Submission.buildLayerCommand(
                cuesubmit.Layer.LayerData.buildFactory(**MAYA_LAYER_DATA), silent=False)
        self.assertEqual(
            'Render -r file -s #FRAME_START# -e #FRAME_END# -cam renderCam /path/to/scene.ma',
            command)

    def testTupleKeysWithConfigUsesDynamicBuilder(self):
        with configFileLoaded():
            command = cuesubmit.Submission.buildLayerCommand(
                cuesubmit.Layer.LayerData.buildFactory(**NUKE_DYNAMIC_LAYER_DATA),
                silent=True)
        self.assertEqual(
            'configured-nuke -X Write1 -F #FRAME_START#-#FRAME_END#'
            ' -x "/path/to/script.nk"',
            command)

    def testEmptyCmdWithConfigUsesDynamicCommand(self):
        with configFileLoaded():
            command = cuesubmit.Submission.buildLayerCommand(
                cuesubmit.Layer.LayerData.buildFactory(
                    name='arbitraryNukeLayer_name',
                    layerType=cuesubmit.JobTypes.JobTypes.NUKE,
                    cmd={}),
                silent=True)
        self.assertEqual('configured-nuke', command)

    def testUnknownLayerTypeWithConfig(self):
        layer = cuesubmit.Layer.LayerData.buildFactory(
            name='arbitraryHoudiniLayer_name', layerType='Houdini', cmd={'arg': 'value'})
        with configFileLoaded():
            self.assertEqual(
                'Error: unrecognized layer type Houdini',
                cuesubmit.Submission.buildLayerCommand(layer, silent=True))
            with self.assertRaises(ValueError):
                cuesubmit.Submission.buildLayerCommand(layer, silent=False)

    def testShortStringKeysWithConfig(self):
        # A 3-char string key would unpack silently inside buildDynamicCmd;
        # the built-in builder must handle it instead (issue #2077).
        with configFileLoaded():
            command = cuesubmit.Submission.buildLayerCommand(
                cuesubmit.Layer.LayerData.buildFactory(**SHORT_STRING_KEY_LAYER_DATA),
                silent=True)
        self.assertEqual('nuke -F #IFRAME# -x /path/to/script.nk', command)


if __name__ == '__main__':
    unittest.main()
