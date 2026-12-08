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


"""Custom delegate classes for drawing items in a tree widget."""


from __future__ import absolute_import
from __future__ import print_function
from __future__ import division

from builtins import str
from builtins import range
from math import ceil

from qtpy import QtCore
from qtpy import QtGui
from qtpy import QtWidgets

import opencue

import cuegui.Constants
import cuegui.Style


RGB_FRAME_STATE = {opencue.api.job_pb2.SUCCEEDED: QtGui.QColor(55, 200, 55),
                   opencue.api.job_pb2.RUNNING: QtGui.QColor(200, 200, 55),
                   opencue.api.job_pb2.WAITING: QtGui.QColor(135, 207, 235),
                   opencue.api.job_pb2.DEPEND: QtGui.QColor(160, 32, 240),
                   opencue.api.job_pb2.DEAD: QtGui.QColor(255, 0, 0),
                   opencue.api.job_pb2.EATEN: QtGui.QColor(150, 0, 0)}

# This controls display order
FRAME_STATES = (opencue.api.job_pb2.SUCCEEDED,
                opencue.api.job_pb2.RUNNING,
                opencue.api.job_pb2.WAITING,
                opencue.api.job_pb2.DEPEND,
                opencue.api.job_pb2.DEAD,
                opencue.api.job_pb2.EATEN)

NO_PEN = QtGui.QPen(QtCore.Qt.NoPen)
NO_BRUSH = QtGui.QBrush(QtCore.Qt.NoBrush)

# Role of the data drawn by the JobBookingBarDelegate, see
# JobBookingBarDelegate.bookingData. Items that do not provide it are
# looked up on every paint. Kept clear of the small UserRole offsets, which
# other trees give their own meanings.
BOOKING_ROLE = QtCore.Qt.UserRole + 100


class AbstractDelegate(QtWidgets.QItemDelegate):
    """Base delegate class.

    Handles drawing of items for the TreeWidget. Provides special handling
    for selected jobs in order to still display background color."""

    __colorInvalid = QtGui.QColor()
    __brushSelected = QtGui.QBrush(QtCore.Qt.Dense4Pattern)
    __colorUsed = QtGui.QColor(255, 0, 0)
    __colorFree = QtGui.QColor(0, 255, 0)

    def __init__(self, parent, *args):
        QtWidgets.QItemDelegate.__init__(self, parent, *args)

    def paint(self, painter, option, index):
        """Paint QItem"""
        if option.state & QtWidgets.QStyle.State_Selected:
            # If selected cell
            self._paintSelected(painter, option, index)
        else:
            # Everything else
            QtWidgets.QItemDelegate.paint(self, painter, option, index)

    def _paintDifferenceBar(self, painter, option, index, used, total):
        if not total or total <= 0:
            return
        painter.save()
        try:
            self._drawBackground(painter, option, index)

            # Padding (2px top/bottom) keeps the bar visible on platforms
            # where Qt's default tree row is short — notably macOS, where
            # rows are ~14-16px tall. Larger padding (e.g. 6px) consumes
            # the entire row on macOS and the bar disappears.
            rect = option.rect.adjusted(2, 2, -2, -2)
            # Clamp used to [0, total]. Down or misreporting hosts can publish free > total
            used = max(0, min(used, total))
            ratio = rect.width() / float(total)
            length = int(ceil(ratio * used))
            painter.setClipRect(rect)
            painter.fillRect(rect,
                             self.__colorUsed)
            painter.fillRect(rect.adjusted(length, 0, 0, 0),
                             self.__colorFree)

            if option.state & QtWidgets.QStyle.State_Selected:
                self._drawSelectionOverlay(painter, option)
        finally:
            painter.restore()
            del painter

    @staticmethod
    def _drawProgressBar(painter, rect, frameStateTotals):
        """Returns the list that defines the column.
        @type  painter: QPainter
        @param painter: The painter to draw with
        @type  rect: QRect
        @param rect: The area to draw in
        @type  frameStateTotals: dict
        @param frameStateTotals: Dictionary of frame states and their amount"""
        ratio = rect.width() / float(sum(frameStateTotals.values()))
        for frameState in FRAME_STATES:
            length = int(ceil(ratio * frameStateTotals[frameState]))
            if length > 0:
                rect.setWidth(length)
                painter.fillRect(rect, RGB_FRAME_STATE[frameState])
                rect.setX(rect.x() + length)

    def _paintSelected(self, painter, option, index):
        painter.save()
        try:
            self._drawBackground(painter, option, index)

            # Draw the selection overlay
            self._drawSelectionOverlay(painter, option)

            # Draw the icon, if any
            value = index.data(QtCore.Qt.DecorationRole)
            if value is not None:
                icon = QtGui.QIcon(value)
                icon.paint(painter,
                           option.rect.adjusted(3, 1, -1, -1),
                           QtCore.Qt.AlignLeft)
                option.rect.adjust(22, 0, 0, 0)

            # Draw the text
            painter.setPen(QtGui.QColor(index.data(QtCore.Qt.ForegroundRole)))
            painter.drawText(option.rect.adjusted(3, -1, -3, 0),
                             QtCore.Qt.AlignLeft | QtCore.Qt.AlignVCenter,
                             str(index.data(QtCore.Qt.DisplayRole)))
        finally:
            painter.restore()
            del painter

    @staticmethod
    def _drawBackground(painter, option, index):
        # Draw the background color
        painter.setPen(NO_PEN)
        role = index.data(QtCore.Qt.BackgroundRole)
        if role is not None:
            painter.setBrush(QtGui.QBrush(role))
        else:
            painter.setBrush(NO_BRUSH)
        painter.drawRect(option.rect)

    def _drawSelectionOverlay(self, painter, option):
        # Draw the selection
        if option.rect.width() > 0:
            selectionPen = QtGui.QPen(self.__colorInvalid)
            selectionPen.setWidth(0)
            painter.setPen(selectionPen)
            painter.setBrush(self.__brushSelected)
            painter.drawRect(option.rect)


class JobBookingBarDelegate(AbstractDelegate):
    """Delegate for the job booking bar."""

    def __init__(self, parent, *args):
        AbstractDelegate.__init__(self, parent, *args)

    @staticmethod
    def bookingData(job):
        """Returns the data the bar is drawn from.
        @type  job: opencue.wrappers.job.Job
        @param job: The job
        @rtype:  tuple
        @return: running frames, waiting frames, reserved cores, min cores
                 and max cores"""
        return (job.data.job_stats.running_frames, job.data.job_stats.waiting_frames,
                job.data.job_stats.reserved_cores, job.data.min_cores, job.data.max_cores)

    def paint(self, painter, option, index):
        # Only if job
        if index.data(QtCore.Qt.UserRole) == cuegui.Constants.TYPE_JOB and \
           option.rect.width() > 30:
            booking = index.data(BOOKING_ROLE)
            if booking is None:
                # This itemFromIndex could cause problems
                booking = self.bookingData(self.parent().itemFromIndex(index).rpcObject)
            jobRunning, jobWaiting, reservedCores, minCores, maxCores = booking

            rect = option.rect.adjusted(12, 6, -12, -6)

            painter.save()
            try:
                self._drawBackground(painter, option, index)

                try:
                    # pylint: disable=broad-except
                    try:
                        cores_per_frame = float(reservedCores / jobRunning)
                    except Exception:
                        cores_per_frame = float(6 / 1)
                    jobMin = int(minCores / cores_per_frame)
                    jobMax = int(maxCores / cores_per_frame)
                    ratio = rect.width() / float(jobRunning + jobWaiting)

                    if jobWaiting:
                        painter.fillRect(
                            rect.adjusted(0, 2, 0, -2),
                            RGB_FRAME_STATE[opencue.api.job_pb2.WAITING])

                    if jobRunning:
                        painter.fillRect(
                            rect.adjusted(0, 0, -int(ceil(ratio * jobWaiting)), 0),
                            RGB_FRAME_STATE[opencue.api.job_pb2.RUNNING])

                    painter.setPen(cuegui.Style.ColorTheme.PAUSE_ICON_COLOUR)
                    x = min(rect.x() + ratio * jobMin, option.rect.right() - 9)
                    painter.drawLine(x, option.rect.y(), x,
                                     option.rect.y() + option.rect.height())

                    painter.setPen(cuegui.Style.ColorTheme.KILL_ICON_COLOUR)
                    x = min(rect.x() + ratio * jobMax, option.rect.right() - 6)
                    painter.drawLine(x, option.rect.y(), x,
                                     option.rect.y() + option.rect.height())

                except ZeroDivisionError:
                    pass

            finally:
                painter.restore()
                del painter
        else:
            AbstractDelegate.paint(self, painter, option, index)


class SubBookingBarDelegate(AbstractDelegate):
    """Delegate for the subscription booking bar."""

    def __init__(self, parent, *args):
        AbstractDelegate.__init__(self, parent, *args)

    def paint(self, painter, option, index):
        # This itemFromIndex could cause problems
        sub = self.parent().itemFromIndex(index).rpcObject

        # The total allocation core count x 100 to match sub value; 0 (background only)
        # until the allocation has been fetched
        alloc_obj = index.data(QtCore.Qt.DisplayRole)
        alloc_size = alloc_obj.data.stats.cores * 100 if alloc_obj is not None else 0

        rect = option.rect.adjusted(12, 6, -12, -6)
        painter.save()
        try:
            self._drawBackground(painter, option, index)
            try:
                subRunning = sub.data.reserved_cores
                subMin = int(sub.data.size)
                subMax = int(sub.data.burst)
                ratio = rect.width() / alloc_size

                if alloc_size:
                    painter.fillRect(
                        rect.adjusted(0, 2, 0, -2),
                        RGB_FRAME_STATE[opencue.api.job_pb2.WAITING])

                if subRunning:
                    painter.fillRect(
                        rect.adjusted(0, 0, -int(ceil(ratio * (alloc_size - subRunning))), 0),
                        RGB_FRAME_STATE[opencue.api.job_pb2.RUNNING])

                painter.setPen(cuegui.Style.ColorTheme.PAUSE_ICON_COLOUR)
                x = min(rect.x() + ratio * subMin, option.rect.right() - 9)
                painter.drawLine(x, option.rect.y(), x,
                                    option.rect.y() + option.rect.height())

                painter.setPen(cuegui.Style.ColorTheme.KILL_ICON_COLOUR)
                x = min(rect.x() + ratio * subMax, option.rect.right() - 6)
                painter.drawLine(x, option.rect.y(), x,
                                    option.rect.y() + option.rect.height())

            except ZeroDivisionError:
                pass

        finally:
            painter.restore()
            del painter


class JobThinProgressBarDelegate(AbstractDelegate):
    """Delegate for a small job progress bar."""

    def __init__(self, parent, *args):
        AbstractDelegate.__init__(self, parent, *args)

    def paint(self, painter, option, index):
        # Only if job
        if index.data(QtCore.Qt.UserRole) == cuegui.Constants.TYPE_JOB:
            frameStateTotals = index.data(QtCore.Qt.UserRole + 1)
            painter.save()
            try:
                self._drawBackground(painter, option, index)

                self._drawProgressBar(painter,
                                      option.rect.adjusted(0, 6, 0, -6),
                                      frameStateTotals)

                if option.state & QtWidgets.QStyle.State_Selected:
                    self._drawSelectionOverlay(painter, option)
            finally:
                painter.restore()
                del painter
        else:
            AbstractDelegate.paint(self, painter, option, index)


class JobProgressBarDelegate(AbstractDelegate):
    """Delegate for the fullsize job progress bar."""

    def __init__(self, parent, *args):
        AbstractDelegate.__init__(self, parent, *args)

    def paint(self, painter, option, index):
        if index.data(QtCore.Qt.UserRole) == cuegui.Constants.TYPE_JOB:
            # This is a lot of data calls to build this one item
            frameStateTotals = index.data(QtCore.Qt.UserRole + 1)

            complete_tasks = frameStateTotals[opencue.api.job_pb2.SUCCEEDED]
            total_tasks = sum(frameStateTotals.values())
            proc = float(complete_tasks) * 100 / float(total_tasks)
            line = "{0:d} % ({1:d}/{2:d})".format(int(proc), int(complete_tasks), int(total_tasks))

            painter.save()
            try:
                # pylint: disable=broad-except
                try:
                    self._drawProgressBar(painter,
                                          option.rect.adjusted(0, 2, 0, -2),
                                          frameStateTotals)
                    painter.setPen(QtCore.Qt.black)
                    painter.drawText(option.rect, QtCore.Qt.AlignCenter, line)
                except Exception:
                    painter.setPen(QtCore.Qt.red)
                    painter.drawText(option.rect, QtCore.Qt.AlignCenter, "Gui Error")
            finally:
                painter.restore()
                del painter
        else:
            AbstractDelegate.paint(self, painter, option, index)


class HostSwapBarDelegate(AbstractDelegate):
    """Delegate for the host swap field."""

    def __init__(self, parent, *args):
        AbstractDelegate.__init__(self, parent, *args)

    def paint(self, painter, option, index):
        if index.data(QtCore.Qt.UserRole) == cuegui.Constants.TYPE_HOST:
            self._paintDifferenceBar(painter, option, index,
                                     *index.data(QtCore.Qt.UserRole + 1))
        else:
            AbstractDelegate.paint(self, painter, option, index)


class HostMemBarDelegate(AbstractDelegate):
    """Delegate for the host memory field."""

    def __init__(self, parent, *args):
        AbstractDelegate.__init__(self, parent, *args)

    def paint(self, painter, option, index):
        if index.data(QtCore.Qt.UserRole) == cuegui.Constants.TYPE_HOST:
            self._paintDifferenceBar(painter, option, index,
                                     *index.data(QtCore.Qt.UserRole + 2))
        else:
            AbstractDelegate.paint(self, painter, option, index)


class HostGpuBarDelegate(AbstractDelegate):
    """Delegate for the host GPU field."""

    def __init__(self, parent, *args):
        AbstractDelegate.__init__(self, parent, *args)

    def paint(self, painter, option, index):
        if index.data(QtCore.Qt.UserRole) == cuegui.Constants.TYPE_HOST:
            self._paintDifferenceBar(painter, option, index,
                                     *index.data(QtCore.Qt.UserRole + 3))
        else:
            AbstractDelegate.paint(self, painter, option, index)


class HostTempBarDelegate(AbstractDelegate):
    """Delegate for the host temp (/mcp) field."""

    def __init__(self, parent, *args):
        AbstractDelegate.__init__(self, parent, *args)

    def paint(self, painter, option, index):
        if index.data(QtCore.Qt.UserRole) == cuegui.Constants.TYPE_HOST:
            self._paintDifferenceBar(painter, option, index,
                                     *index.data(QtCore.Qt.UserRole + 4))
        else:
            AbstractDelegate.paint(self, painter, option, index)


class HostHistoryDelegate(AbstractDelegate):
    """Delegate for the host history field."""

    # To use this delegate, the host item must have this:
    #   in __init__:
    #        self.coresHistory = [object.coresReserved()]
    #    def update(self, object = None, parent = None):
    #        if object:
    #            self.coresHistory.append(object.coresReserved())
    #            if len(self.coresHistory) > 40:
    #                self.coresHistory.pop(0)
    #        AbstractWidgetItem.update(self, object, parent)

    def __init__(self, parent, *args):
        AbstractDelegate.__init__(self, parent, *args)
        self.__color = QtGui.QColor(55,200,55)
        self.__brush = QtGui.QBrush()
        self.__brush.setColor(self.__color)
        self.__brush.setStyle(QtCore.Qt.SolidPattern)

    def paint(self, painter, option, index):
        if index.data(QtCore.Qt.UserRole) == cuegui.Constants.TYPE_HOST:
            hostItem = self.parent().itemFromIndex(index)
            host = hostItem.rpcObject

            painter.save()
            try:
                self._drawBackground(painter, option, index)

                if len(hostItem.coresHistory) > 1:
                    stepWidth = option.rect.width() / float(len(hostItem.coresHistory) - 1)
                    ratioHeight = (option.rect.height() - 2) / float(host.data.cores)

                    painter.setPen(QtCore.Qt.black)
                    painter.drawRect(option.rect)

                    painter.setPen(self.__color)

                    points = QtGui.QPolygon(len(hostItem.coresHistory) + 2)
                    points.setPoint(0, option.rect.bottomLeft())
                    num = 1
                    # pylint: disable=consider-using-enumerate
                    for i in range(len(hostItem.coresHistory)):
                        points.setPoint(
                            num, option.rect.x() + stepWidth * i,
                            option.rect.bottom() - ratioHeight * hostItem.coresHistory[i])
                        num += 1
                    points.setPoint(num, option.rect.bottomRight())

                    painter.setBrush(self.__brush)

                    painter.drawPolygon(points)

                if option.state & QtWidgets.QStyle.State_Selected:
                    self._drawSelectionOverlay(painter, option)
            finally:
                painter.restore()
                del painter
        else:
            AbstractDelegate.paint(self, painter, option, index)


class ItemDelegate(AbstractDelegate):
    """Generic item delegate class."""

    def __init__(self, parent, *args):
        AbstractDelegate.__init__(self, parent, *args)

    def paint(self, painter, option, index):
        AbstractDelegate.paint(self, painter, option, index)


class ProgressDelegate(AbstractDelegate):
    """Delegate for displaying layer progress."""

    # Drawn manually rather than via QStyle.CE_ProgressBar: the macOS native
    # (aqua) style ignores opts.rect inside item-view delegate paints and
    # renders a thin animated indicator at the row's leftmost cell, painting
    # a stray blue line over the Name column.
    __colorBackground = QtGui.QColor(60, 60, 60)
    __colorChunk = QtGui.QColor(55, 200, 55)

    def __init__(self, parent, *args):
        AbstractDelegate.__init__(self, parent, *args)

    def paint(self, painter, option, index):
        if index.data(QtCore.Qt.UserRole) == cuegui.Constants.TYPE_LAYER:
            layer = self.parent().itemFromIndex(index).rpcObject
            progress = max(0, min(100, int(layer.percentCompleted())))

            painter.save()
            try:
                self._drawBackground(painter, option, index)

                rect = option.rect.adjusted(2, 2, -2, -2)
                painter.fillRect(rect, self.__colorBackground)
                if progress > 0 and rect.width() > 0:
                    fillWidth = int(ceil(rect.width() * progress / 100.0))
                    painter.fillRect(
                        QtCore.QRect(rect.x(), rect.y(), fillWidth, rect.height()),
                        self.__colorChunk)

                painter.setPen(QtCore.Qt.black)
                painter.drawText(option.rect, QtCore.Qt.AlignCenter,
                                 "{0:d} %".format(progress))

                if option.state & QtWidgets.QStyle.State_Selected:
                    self._drawSelectionOverlay(painter, option)
            finally:
                painter.restore()
                del painter
        else:
            AbstractDelegate.paint(self, painter, option, index)

    def sizeHint(self, option, index):
        """Delete both option and index and return a new qsize"""
        del option
        del index
        return QtCore.QSize(12, 12) # pylint: disable=no-member
