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


"""Tests for the RQD gRPC service."""

import unittest
from unittest import mock

import grpc

from opencue_proto import report_pb2, rqd_pb2
from rqd import rqdservicers


class RunningFrameStatusTests(unittest.TestCase):
    """Exercise the status handler with a real protobuf request."""

    def setUp(self):
        self.core = mock.Mock()
        self.servicer = rqdservicers.RqdInterfaceServicer(self.core)
        self.context = mock.Mock()
        self.request = rqd_pb2.RqdStaticGetRunningFrameStatusRequest(frame_id="frame-1")

    def test_running_frame(self):
        """Return the frame information from the core."""
        info = report_pb2.RunningFrameInfo(frame_id="frame-1")
        self.core.getRunningFrame.return_value.runningFrameInfo.return_value = info

        response = self.servicer.GetRunningFrameStatus(self.request, self.context)

        self.core.getRunningFrame.assert_called_once_with("frame-1")
        self.assertEqual(response.running_frame_info, info)
        self.context.set_code.assert_not_called()

    def test_missing_frame(self):
        """Report the missing ID to the caller with NOT_FOUND."""
        self.core.getRunningFrame.return_value = None

        response = self.servicer.GetRunningFrameStatus(self.request, self.context)

        self.core.getRunningFrame.assert_called_once_with("frame-1")
        self.context.set_code.assert_called_once_with(grpc.StatusCode.NOT_FOUND)
        self.assertIn("frame-1", self.context.set_details.call_args[0][0])
        self.assertFalse(response.HasField("running_frame_info"))
