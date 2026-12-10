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


"""Tree widget to display a list of monitored jobs."""


from __future__ import absolute_import
from __future__ import print_function
from __future__ import division

from future.utils import iteritems
from builtins import map
import functools
import time
import pickle

from qtpy import QtCore
from qtpy import QtGui
from qtpy import QtWidgets

import opencue

import cuegui.AbstractTreeWidget
import cuegui.AbstractWidgetItem
import cuegui.Constants
import cuegui.ItemDelegate
import cuegui.Logger
import cuegui.MenuActions
import cuegui.Style
import cuegui.Utils

from cuegui.cueguiplugin import loader as plugin_loader


logger = cuegui.Logger.getLogger(__file__)

COLUMN_NAME = 0
COLUMN_COMMENT = 1
COLUMN_AUTOEAT = 2
COLUMN_STATE = 3


def displayState(job):
    """Returns the string to display in the status for the given job
    @type  job: job
    @param job: The job to check the status of
    @rtype:  string
    @return: The status of the job for display"""
    if job.data.state == opencue.api.job_pb2.FINISHED:
        return "Finished"
    if job.data.is_paused:
        return "Paused"
    if job.data.job_stats.dead_frames > 0:
        return "Failing"
    if (job.data.job_stats.depend_frames and
        job.data.job_stats.depend_frames == job.data.job_stats.pending_frames and
            job.data.job_stats.running_frames == 0):
        return "Dependency"
    return "In Progress"

def sortableKey(key, datetime_key):
    """
    Returns a sortable key that sets apart similar keys using time_key

    @type  key: string or int
    @param key: A key used for sorting
    @type  datetime_key: int
    @param datetime_key: Date time represented as an integer
    @rtype:  string or float
    @return: datetime_key appended to key if key is a string,
             the 0.datetime_key summed to key if key is an int
    """
    if isinstance(key, int) and isinstance(datetime_key, int):
        return float(str(key)+"."+str(datetime_key))
    return str(key) + str(datetime_key)

class JobMonitorTree(cuegui.AbstractTreeWidget.AbstractTreeWidget):
    """Tree widget to display a list of monitored jobs."""

    __loadMine = True
    __groupByMode = "Clear"  # Options: "Clear", "Dependent", "Show-Shot", "Show-Shot-Username"
    view_object = QtCore.Signal(object)

    # Unified color presets: RGB tuple -> (color_name, sort_key)
    _USER_COLOR_PRESETS = {
        (50, 50, 100): ("Dark Blue", 1),
        (100, 100, 50): ("Dark Yellow", 2),
        (0, 50, 0): ("Dark Green", 3),
        (50, 30, 0): ("Dark Brown", 4),
        (80, 0, 80): ("Purple", 5),
        (0, 80, 80): ("Teal", 6),
        (100, 50, 0): ("Orange", 7),
        (70, 0, 35): ("Maroon", 8),
        (0, 60, 30): ("Forest Green", 9),
        (90, 60, 90): ("Lavender", 10),
        (100, 0, 50): ("Crimson", 11),
        (0, 50, 100): ("Navy", 12),
        (80, 80, 0): ("Olive", 13),
        (60, 20, 60): ("Plum", 14),
        (30, 70, 70): ("Slate", 15),
    }

    def __init__(self, parent):
        self.ticksWithoutUpdate = 0

        self.startColumnsForType(cuegui.Constants.TYPE_JOB)
        self.addColumn("Job", 470, id=1,
                       data=lambda job: job.data.name,
                       sort=lambda job: sortableKey(job.data.name, job.data.start_time),
                       tip="The name of the job: show-shot-user_uniqueName")
        self.addColumn("_Comment", 20, id=2,
                       sort=lambda job: job.data.has_comment,
                       tip="A comment icon will appear if a job has a comment. You\n"
                           "may click on it to view the comments.")
        self.addColumn("_Autoeat", 20, id=3,
                       sort=lambda job: job.data.auto_eat,
                       tip="If the job has auto eating enabled, a pac-man icon\n"
                           "will appear here and all frames that become dead will\n"
                           "automatically be eaten.")
        # pylint: disable=unnecessary-lambda
        self.addColumn("State", 80, id=4,
                       data=lambda job: displayState(job),
                       sort=lambda job: sortableKey(displayState(job), job.data.start_time),
                       tip="The state of each job.\n"
                           "In Progress \t The job is on the queue\n"
                           "Failing \t The job has dead frames\n"
                           "Paused \t The job has been paused\n"
                           "Finished \t The job has finished and is no longer in the queue")
        self.addColumn("Done/Total", 90, id=5,
                       data=lambda job: "%d of %d" % (job.data.job_stats.succeeded_frames,
                                                      job.data.job_stats.total_frames),
                       sort=lambda job: sortableKey(job.data.job_stats.succeeded_frames,
                                                    job.data.start_time),
                       tip="The number of succeeded frames vs the total number\n"
                           "of frames in each job.")
        self.addColumn("Running", 60, id=6,
                       data=lambda job: job.data.job_stats.running_frames,
                       sort=lambda job: sortableKey(job.data.job_stats.running_frames,
                                                    job.data.start_time),
                       tip="The number of running frames in each job,")
        self.addColumn("Dead", 50, id=7,
                       data=lambda job: job.data.job_stats.dead_frames,
                       sort=lambda job: sortableKey(job.data.job_stats.dead_frames,
                                                    job.data.start_time),
                       tip="Total number of dead frames in each job.")
        self.addColumn("Eaten", 50, id=8,
                       data=lambda job: job.data.job_stats.eaten_frames,
                       sort=lambda job: sortableKey(job.data.job_stats.eaten_frames,
                                                    job.data.start_time),
                       tip="Total number of eaten frames in each job.")
        self.addColumn("Wait", 60, id=9,
                       data=lambda job: job.data.job_stats.waiting_frames,
                       sort=lambda job: sortableKey(job.data.job_stats.waiting_frames,
                                                    job.data.start_time),
                       tip="The number of waiting frames in each job,")
        self.addColumn("MaxRss", 55, id=10,
                       data=lambda job: cuegui.Utils.memoryToString(job.data.job_stats.max_rss),
                       sort=lambda job: sortableKey(job.data.job_stats.max_rss,
                                                    job.data.start_time),
                       tip="The maximum RSS memory used any single frame in each job.")
        self.addColumn("MaxPss", 55, id=11,
                       data=lambda job: cuegui.Utils.memoryToString(job.data.job_stats.max_pss),
                       sort=lambda job: sortableKey(job.data.job_stats.max_pss,
                                                    job.data.start_time),
                       tip="The maximum PSS memory used any single frame in each job.")
        self.addColumn("Age", 50, id=12,
                       data=lambda job: (cuegui.Utils.secondsToHHHMM((job.data.stop_time or
                                                               time.time()) - job.data.start_time)),
                       sort=lambda job: ((job.data.stop_time or time.time()) - job.data.start_time),
                       tip="The HOURS:MINUTES that the job has spent in the queue.")
        self.addColumn("Launched", 100, id=13,
                       data=lambda job: cuegui.Utils.dateToMMDDHHMM(job.data.start_time),
                       sort=lambda job: job.data.start_time,
                       tip="The time when the job was launched.")
        self.addColumn("Eligible", 100, id=14,
                       data=lambda job: cuegui.Utils.dateToMMDDHHMM(job.data.eligible_time),
                       sort=lambda job: job.data.eligible_time,
                       tip="The time the job became eligible to run - i.e. when it left\n"
                           "a dependency state. Jobs that were never blocked by a dependency\n"
                           "show the job's submission time.")
        self.addColumn("Finished", 100, id=15,
                       data=lambda job: (job.data.stop_time > 0
                                         and cuegui.Utils.dateToMMDDHHMM(job.data.stop_time)
                                         or ""),
                       sort=lambda job: job.data.stop_time,
                       tip="The time when the job ended.")
        self.addColumn("User Color", 100, id=16,
                       data=lambda job: self._getUserColorName(cuegui.Utils.getObjectKey(job)),
                       sort=lambda job: self._getUserColorSortKey(cuegui.Utils.getObjectKey(job)),
                       tip="User-assigned color for this job.\n"
                           "Click column header to sort by color.")
        self.addColumn("Progress", 0, id=17,
                       delegate=cuegui.ItemDelegate.JobProgressBarDelegate,
                       tip="A visual overview of the progress of each job.\n"
                           "Green \t is succeeded\n"
                           "Yellow \t is running\n"
                           "Red \t is dead\n"
                           "Purple \t is waiting on a dependency\n"
                           "Light Blue \t is waiting to be booked")

        cuegui.AbstractTreeWidget.AbstractTreeWidget.__init__(self, parent)

        self.__jobTimeLoaded = {}
        self.__userColors = {}
        self.__dependentJobs = {}
        self._dependent_items = {}
        self.__reverseDependents = {}
        # addJob calls in the order they started, and the last one applied per job.
        self.__addJobSeq = 0
        self.__addJobApplied = {}
        self.__groupItems = {}  # For Show-Shot and Show-Shot-Username grouping
        self.__groupExpansionState = {}  # Track expansion state of group items
        self.local_plugin_saved_values = {}
        # Used to build right click context menus
        self.__menuActions = cuegui.MenuActions.MenuActions(
            self, self.updateSoon, self.selectedObjects)

        self.setAcceptDrops(True)
        self.setDropIndicatorShown(True)
        self.setDragEnabled(True)
        self.setDragDropMode(QtWidgets.QAbstractItemView.DragDrop)

        # pylint: disable=no-member
        self.itemClicked.connect(self.__itemSingleClickedCopy)
        self.itemClicked.connect(self.__itemSingleClickedComment)
        self.app.job_not_found.connect(self.__handleJobNotFound)
        # pylint: enable=no-member

        # Track jobs that have been notified as not found to avoid duplicate popups
        self.__notifiedJobsNotFound = set()

        # Batch job-not-found notifications to show in a single dialog
        self.__pendingNotFoundJobs = []
        self.__notFoundTimer = None

        self.__load = {}
        self.startTicksUpdate(20, False, 60)

    def _getUserColorName(self, objectKey):
        """Returns the display name for a user color.

        @type  objectKey: str
        @param objectKey: The object key (e.g., "Job.abc123")
        @rtype:  str
        @return: Color name, "RGB(R,G,B)" for custom RGB, or empty string if no color
        """
        if objectKey not in self.__userColors:
            return ""

        color = self.__userColors[objectKey]
        rgb = (color.red(), color.green(), color.blue())

        if rgb in self._USER_COLOR_PRESETS:
            return self._USER_COLOR_PRESETS[rgb][0]
        # Return RGB format for custom colors
        return f"RGB({rgb[0]},{rgb[1]},{rgb[2]})"

    def _getUserColorSortKey(self, objectKey):
        """Returns a numeric sort key for a user color.

        Jobs without colors sort first (0), preset colors 1-15 sort in order,
        and custom RGB colors sort last with unique keys based on RGB values.

        @type  objectKey: str
        @param objectKey: The object key (e.g., "Job.abc123")
        @rtype:  int
        @return: Sort key value (0=no color, 1-15=preset, 16000000+=custom with RGB)
        """
        if objectKey not in self.__userColors:
            return 0

        color = self.__userColors[objectKey]
        rgb = (color.red(), color.green(), color.blue())

        if rgb in self._USER_COLOR_PRESETS:
            return self._USER_COLOR_PRESETS[rgb][1]
        # For custom colors, create unique sort key from RGB values
        # Base 16000000 ensures custom colors sort after preset colors (1-15)
        # Formula: 16000000 + (R * 10000 + G * 100 + B)
        return 16000000 + (rgb[0] * 10000 + rgb[1] * 100 + rgb[2])

    def tick(self):
        if self.__load:
            __jobs = self.__load.copy()
            self.__load.clear()
            self._processUpdate(None, __jobs)

        if self.tickNeedsUpdate():
            self.ticksWithoutUpdate = 0
            self._update()
            return

        self.updateJobCount()
        self.ticksWithoutUpdate += 1

    def updateJobCount(self):
        """Called at every tick. The total number of monitored
        jobs is added to the column header
        """
        count = 0
        iterator = QtWidgets.QTreeWidgetItemIterator(self)
        while iterator.value():
            count += 1
            iterator += 1

        self.headerItem().setText(0, "Job [Total Count: {}]".format(count))

    def __itemSingleClickedCopy(self, item, col):
        """Called when an item is clicked on. Copies selected object names to
        the middle click selection clip board.
        @type  item: QTreeWidgetItem
        @param item: The item clicked on
        @type  col: int
        @param col: The column clicked on"""
        del item
        del col
        selected = [job.data.name for job in self.selectedObjects() if cuegui.Utils.isJob(job)]
        if selected:
            QtWidgets.QApplication.clipboard().setText(
                " ".join(selected), QtGui.QClipboard.Selection)

    def __itemSingleClickedComment(self, item, col):
        """If the comment column is clicked on, and there is a comment on the
        job, this pops up the comments dialog
        @type  item: QTreeWidgetItem
        @param item: The item clicked on
        @type  col: int
        @param col: The column clicked on"""
        if hasattr(item, 'rpcObject'):
            job = item.rpcObject
            if col == COLUMN_COMMENT and job.isCommented():
                self.__menuActions.jobs().viewComments([job])

    def __handleJobNotFound(self, job):
        """Handle a job not found signal by batching notifications and removing the job.
        @type  job: opencue.wrappers.job.Job
        @param job: The job that was not found"""
        if job is None:
            return

        jobKey = cuegui.Utils.getObjectKey(job)

        # Avoid showing duplicate popups for the same job
        if jobKey in self.__notifiedJobsNotFound:
            return

        self.__notifiedJobsNotFound.add(jobKey)

        # Find and remove the job from the list
        if jobKey in self._items:
            item = self._items[jobKey]
            self.removeItem(item)

        # Only show notification dialog if enabled in config
        if cuegui.Constants.NOTIFY_JOB_NOT_FOUND:
            # Add job name to pending list for batched notification
            jobName = job.data.name if hasattr(job, 'data') else str(job)
            self.__pendingNotFoundJobs.append(jobName)

            # Start or restart the timer to batch multiple notifications
            if self.__notFoundTimer is None:
                self.__notFoundTimer = QtCore.QTimer(self)
                self.__notFoundTimer.setSingleShot(True)
                self.__notFoundTimer.timeout.connect(self.__showBatchedJobNotFoundDialog)
            self.__notFoundTimer.start(500)  # 500ms delay to collect multiple notifications

        # Clean up the notification tracking after a delay to allow re-notification
        # if the user adds the same job again later
        QtCore.QTimer.singleShot(5000, lambda: self.__notifiedJobsNotFound.discard(jobKey))

    def __showBatchedJobNotFoundDialog(self):
        """Show a single dialog for all pending job-not-found notifications."""
        if not self.__pendingNotFoundJobs:
            return

        jobNames = self.__pendingNotFoundJobs[:]
        self.__pendingNotFoundJobs.clear()

        if len(jobNames) == 1:
            message = (
                f"The job '{jobNames[0]}' is no longer available.\n\n"
                "The job has been moved to historical data and is no longer "
                "accessible through the live job interface.\n\n"
                "The job has been removed from the monitor list."
            )
            QtWidgets.QMessageBox.warning(
                self,
                "Job No Longer Available",
                message
            )
        else:
            # Use a custom dialog with scrollable area for many jobs
            dialog = QtWidgets.QDialog(self)
            dialog.setWindowTitle("Jobs No Longer Available")
            dialog.setMinimumWidth(500)
            dialog.setMaximumHeight(600)

            layout = QtWidgets.QVBoxLayout(dialog)

            # Header label
            headerLabel = QtWidgets.QLabel(
                f"The following {len(jobNames)} jobs are no longer available:"
            )
            layout.addWidget(headerLabel)

            # Scrollable job list
            jobList = "\n".join(f"  • {name}" for name in sorted(jobNames))
            textEdit = QtWidgets.QTextEdit()
            textEdit.setPlainText(jobList)
            textEdit.setReadOnly(True)
            textEdit.setMinimumHeight(150)
            textEdit.setMaximumHeight(350)
            layout.addWidget(textEdit)

            # Footer message
            footerLabel = QtWidgets.QLabel(
                "These jobs have been moved to historical data and are no longer "
                "accessible through the live job interface.\n\n"
                "The jobs have been removed from the monitor list."
            )
            footerLabel.setWordWrap(True)
            layout.addWidget(footerLabel)

            # OK button
            buttonBox = QtWidgets.QDialogButtonBox(QtWidgets.QDialogButtonBox.Ok)
            buttonBox.accepted.connect(dialog.accept)
            layout.addWidget(buttonBox)

            dialog.exec_()

    def startDrag(self, dropActions):
        """Triggers a drag event"""
        cuegui.Utils.startDrag(self, dropActions, self.selectedObjects())

    def dragEnterEvent(self, event):
        """Enter Drag event"""
        cuegui.Utils.dragEnterEvent(event)

    def dragMoveEvent(self, event):
        """Move Drag Event"""
        cuegui.Utils.dragMoveEvent(event)

    def dropEvent(self, event):
        """Drop Drag Event"""
        for job_name in cuegui.Utils.dropEvent(event):
            self.addJob(job_name)

    def setLoadMine(self, value):
        """Enables or disables the autoloading of the user's jobs
        @param value: New loadMine state
        @type  value: boolean or QtCore.Qt.Checked or QtCore.Qt.Unchecked"""
        self.__loadMine = (value is True or value == QtCore.Qt.Checked)

    def setGroupBy(self, mode):
        """Sets the grouping mode for jobs
        @param mode: Grouping mode ("Clear", "Dependent", "Show-Shot", "Show-Shot-Username")
        @type  mode: str"""
        if mode in ["Clear", "Dependent", "Show-Shot", "Show-Shot-Username"]:
            old_mode = self.__groupByMode
            self.__groupByMode = mode

            # If we have existing jobs, regroup them
            if self._items and old_mode != mode:
                current_jobs = {}
                for proxy, item in list(self._items.items()):
                    current_jobs[proxy] = item.rpcObject

                # Process update with new grouping
                if current_jobs:
                    self._processUpdate(None, current_jobs)

            self.updateRequest()

    def addJob(self, job, timestamp=None, loading_from_config=False):
        """Adds a job to the list. With locking"
        @param job: Job can be None, a job object, or a job name.
        @type  job: job, string, None
        @param loading_from_config: Whether or not this method is being called
               for loading jobs found in user config
        @type loading_from_config: bool
        """
        newJobObj = cuegui.Utils.findJob(job)
        if not newJobObj:
            return
        jobKey = cuegui.Utils.getObjectKey(newJobObj)

        # The dependents lookup is many cuebot calls: decide under the lock, fetch
        # without it, then apply under it against the state as it is by then.
        self.ticksLock.lock()
        try:
            self.__addJobSeq += 1
            seq = self.__addJobSeq
            wantDependents = (jobKey not in self.__notifiedJobsNotFound
                              and self.__groupByMode != "Clear"
                              and jobKey not in self.__reverseDependents)
        finally:
            self.ticksLock.unlock()
        dep = []
        failed = None
        if wantDependents:
            # when we are adding jobs manually, we want to calculate
            # all dependencies (active or not), so the user can see
            # all the dependent jobs, even after the main/parent job
            # has finished.
            # When we're loading jobs from user config, we want to
            # only include the active dependents. This is because
            # the dependencies have already been calculated and
            # listed in the config as a flat list, so attempting
            # to re-add them will result in duplicates that will
            # throw off the cleanup loop at the end of this method
            try:
                dep = self.__menuActions.jobs().getRecursiveDependentJobs(
                    [newJobObj], active_only=not loading_from_config)
            except Exception as e:  # pylint: disable=broad-except
                dep = None
                failed = e
            else:
                # Remove dependent if it has the same name as the job
                # - This avoids missing jobs on MonitorJobs
                # - Remove the parent job is necessary to avoid remove
                # the parent job and all the dependents
                # in the step 2 below
                dep = [j for j in dep if j.data.name != newJobObj.data.name]

        self.ticksLock.lock()
        try:
            self.__applyAddJob(seq, newJobObj, jobKey, timestamp, dep)
        finally:
            self.ticksLock.unlock()
        if failed is not None:
            raise failed

    def __applyAddJob(self, seq, newJobObj, jobKey, timestamp, dep):
        """The locked part of addJob. dep is None when the dependents lookup failed:
        the job is then monitored without them.
        Called with ticksLock held."""
        # Concurrent addJob calls (the worker's autoload, the GUI thread) for one job:
        # the lookup of a later call is newer, never overwrite its result.
        if seq < self.__addJobApplied.get(jobKey, 0):
            return
        self.__addJobApplied[jobKey] = seq
        # Skip jobs that were recently marked as not found
        if jobKey in self.__notifiedJobsNotFound:
            return
        if self.__groupByMode == "Clear":
            self.__load[jobKey] = newJobObj
            self.__jobTimeLoaded[jobKey] = timestamp if timestamp else time.time()
            return
        # We'll only add the new job if it's not already listed
        # as a dependent on another job
        if jobKey not in self.__reverseDependents:
            self.__load[jobKey] = newJobObj
            if dep is None:
                return
            self.__dependentJobs[jobKey] = dep
            # we'll also store a reversed dictionary for
            # dependencies with the dependent as key and the main
            # job as the value, this will be used in step 2
            # below to remove jobs that are added here
            # as dependents
            for j in dep:
                depKey = cuegui.Utils.getObjectKey(j)
                self.__reverseDependents[depKey] = newJobObj
                self.__jobTimeLoaded[depKey] = time.time()
            self.__jobTimeLoaded[jobKey] = time.time()

        for j in self.__reverseDependents:
            if j in self.__load:
                del self.__load[j]

    def getJobProxies(self):
        """Get a list of the JobProxies that are being monitored in the session
         which will be saved to the config file

         Returning a sorted list based on the most recent timestamp - restoring jobs is capped
         by LOAD_LIMIT, so restore the most recent jobs the user added to their session

        :return: list of tuples of the JobId and timestamp
        """
        jobIdsTimeLoaded = []

        for jobProxy, _ in self._items.items():
            try:
                jobIdsTimeLoaded.append((jobProxy, self.__jobTimeLoaded[jobProxy]))
            except KeyError:
                # set timestamp to epoch time if timestamp not found
                jobIdsTimeLoaded.append((jobProxy, 0))

        # sort list on recent timestamps, only restoring the first n jobs (defined by LOAD_LIMIT)
        return list(sorted(jobIdsTimeLoaded, key=lambda x: x[1], reverse=True))

    def _removeItem(self, item):
        """Removes an item from the TreeWidget without locking
        @param item: A tree widget item
        @type  item: AbstractTreeWidgetItem"""
        self.app.unmonitor.emit(item.rpcObject)
        # pylint: disable=protected-access
        cuegui.AbstractTreeWidget.AbstractTreeWidget._removeItem(self, item)

        jobKey = cuegui.Utils.getObjectKey(item.rpcObject)

        # Remove timing information
        self.__jobTimeLoaded.pop(jobKey, "")
        self.__addJobApplied.pop(jobKey, None)

        try:
            # Remove dependent jobs and reverse dependencies
            dependent_jobs = self.__dependentJobs.get(jobKey, [])
            for djob in dependent_jobs:
                dkey = cuegui.Utils.getObjectKey(djob)
                self.__reverseDependents.pop(dkey, None)
                # Also remove from dependent items if present
                self._dependent_items.pop(dkey, None)

            # Remove the job from dependent jobs dictionary
            self.__dependentJobs.pop(jobKey, None)

            # Remove from reverse dependencies if this job is a dependent
            self.__reverseDependents.pop(jobKey, None)

            # Remove from dependent items if present
            self._dependent_items.pop(jobKey, None)

            # Remove expansion state
            self.__groupExpansionState.pop(jobKey, None)

        except KeyError:
            # Some items might not be in all dictionaries, which is fine
            pass

    def removeAllItems(self):
        """Notifies the other widgets of each item being unmonitored, then calls
        the the AbstractTreeWidget.removeAllItems like normal"""
        for proxy in list(self._items.keys()):
            self.app.unmonitor.emit(proxy)
            if proxy in self.__jobTimeLoaded:
                del self.__jobTimeLoaded[proxy]
        self.__dependentJobs.clear()
        self.__reverseDependents.clear()
        self.__groupItems.clear()
        self._dependent_items.clear()
        self.__groupExpansionState.clear()
        self.__addJobApplied.clear()
        cuegui.AbstractTreeWidget.AbstractTreeWidget.removeAllItems(self)

    def removeFinishedItems(self):
        """Removes finished jobs"""
        # When in grouped modes, we need to search within group items as well
        items_to_remove = []
        groups_to_check = set()

        # First check root level items
        for item in self.findItems("Finished", QtCore.Qt.MatchFixedString, COLUMN_STATE):
            items_to_remove.append(item)

        # If we're in a grouped mode, also check within group items
        if self.__groupByMode in ["Show-Shot", "Show-Shot-Username"]:
            # Iterate through all group items
            for group_key, group_item in self.__groupItems.items():
                # Check children of each group
                for i in range(group_item.childCount()):
                    child = group_item.child(i)
                    # Check if this child job is finished
                    if (hasattr(child, 'rpcObject') and
                            child.rpcObject.data.state == opencue.api.job_pb2.FINISHED):
                        items_to_remove.append(child)
                        groups_to_check.add(group_key)
        elif self.__groupByMode == "Dependent":
            # For dependent mode, check children of parent jobs
            for parent_item in self._items.values():
                for i in range(parent_item.childCount()):
                    child = parent_item.child(i)
                    if (hasattr(child, 'rpcObject') and
                            child.rpcObject.data.state == opencue.api.job_pb2.FINISHED):
                        items_to_remove.append(child)

        # Remove all found finished items
        for item in items_to_remove:
            self.removeItem(item)

        # Clean up empty groups after removing items
        for group_key in groups_to_check:
            group_item = self.__groupItems.get(group_key, None)
            if group_item and group_item.childCount() == 0:
                # Remove empty group
                index = self.indexOfTopLevelItem(group_item)
                if index >= 0:
                    self.takeTopLevelItem(index)
                del self.__groupItems[group_key]

    def getUserColors(self):
        """Returns the colored jobs to be saved"""
        return list(pickle.dumps(self.__userColors))

    def setUserColors(self, state):
        """Sets the colored jobs that were saved"""
        self.__userColors = pickle.loads(bytes(state))

    def getLocalPluginNumFrames(self):
        """Gets default values for the Local Plugin fields"""
        return self.local_plugin_saved_values.get("num_frames", 1)

    def setLocalPluginNumFrames(self, value):
        """Sets default values for the Local Plugin fields"""
        self.local_plugin_saved_values["num_frames"] = value

    def getLocalPluginNumThreads(self):
        """Gets default values for the Local Plugin fields"""
        return self.local_plugin_saved_values.get("num_threads", 1)

    def setLocalPluginNumThreads(self, value):
        """Sets default values for the Local Plugin fields"""
        self.local_plugin_saved_values["num_threads"] = value

    def getLocalPluginNumGpus(self):
        """Gets default values for the Local Plugin fields"""
        return self.local_plugin_saved_values.get("num_gpus", 0)

    def setLocalPluginNumGpus(self, value):
        """Sets default values for the LocalPlugin fields"""
        self.local_plugin_saved_values["num_gpus"] = value

    def getLocalPluginNumMem(self):
        """Gets default values for the LocalPlugin fields"""
        return self.local_plugin_saved_values.get("num_mem", 4)

    def setLocalPluginNumMem(self, value):
        """Sets default values for the LocalPlugin fields"""
        self.local_plugin_saved_values["num_mem"] = value

    def getLocalNumGpuMem(self):
        """Gets default values for the LocalPlugin fields"""
        return self.local_plugin_saved_values.get("num_gpu_mem", 0)

    def setLocalNumGpuMem(self, value):
        """Sets default values for the LocalPlugin fields"""
        self.local_plugin_saved_values["num_gpu_mem"] = value

    def contextMenuEvent(self, e):
        """Creates a context menu when an item is right clicked.
        @param e: Right click QEvent
        @type  e: QEvent"""
        menu = QtWidgets.QMenu()
        menu.setToolTipsVisible(True)

        __selectedObjects = self.selectedObjects()
        __count = len(__selectedObjects)
        jobType = cuegui.Utils.countJobTypes(__selectedObjects)

        self.__menuActions.jobs().addAction(menu, "unmonitor")
        self.__menuActions.jobs().addAction(menu, "view")
        self.__menuActions.jobs().addAction(menu, "copyJobName")
        self.__menuActions.jobs().addAction(menu, "emailArtist")
        self.__menuActions.jobs().addAction(menu, "requestCores")
        self.__menuActions.jobs().addAction(menu, "subscribeToJob")
        self.__menuActions.jobs().addAction(menu, "viewComments")

        if int(self.app.settings.value("DisableDeeding", 0)) == 0:
            self.__menuActions.jobs().addAction(menu, "useLocalCores")

        if cuegui.Constants.OUTPUT_VIEWERS:
            for viewer in cuegui.Constants.OUTPUT_VIEWERS:
                action = QtWidgets.QAction(QtGui.QIcon(":viewoutput.png"),
                                           viewer['action_text'], self)
                action.triggered.connect(
                    functools.partial(cuegui.Utils.viewOutput,
                                    __selectedObjects,
                                    viewer['action_text']))
                menu.addAction(action)

        depend_menu = QtWidgets.QMenu("&Dependencies",self)
        self.__menuActions.jobs().addAction(depend_menu, "viewDepends")
        self.__menuActions.jobs().addAction(depend_menu, "dependWizard")
        depend_menu.addSeparator()
        self.__menuActions.jobs().addAction(depend_menu, "dropExternalDependencies")
        self.__menuActions.jobs().addAction(depend_menu, "dropInternalDependencies")
        menu.addMenu(depend_menu)

        color_menu = QtWidgets.QMenu("&Set user color",self)
        self.__menuActions.jobs().addAction(color_menu, "setUserColor1")
        self.__menuActions.jobs().addAction(color_menu, "setUserColor2")
        self.__menuActions.jobs().addAction(color_menu, "setUserColor3")
        self.__menuActions.jobs().addAction(color_menu, "setUserColor4")
        self.__menuActions.jobs().addAction(color_menu, "setUserColor5")
        self.__menuActions.jobs().addAction(color_menu, "setUserColor6")
        self.__menuActions.jobs().addAction(color_menu, "setUserColor7")
        self.__menuActions.jobs().addAction(color_menu, "setUserColor8")
        self.__menuActions.jobs().addAction(color_menu, "setUserColor9")
        self.__menuActions.jobs().addAction(color_menu, "setUserColor10")
        self.__menuActions.jobs().addAction(color_menu, "setUserColor11")
        self.__menuActions.jobs().addAction(color_menu, "setUserColor12")
        self.__menuActions.jobs().addAction(color_menu, "setUserColor13")
        self.__menuActions.jobs().addAction(color_menu, "setUserColor14")
        self.__menuActions.jobs().addAction(color_menu, "setUserColor15")
        color_menu.addSeparator()
        self.__menuActions.jobs().addAction(color_menu, "setUserCustomColor")
        color_menu.addSeparator()
        self.__menuActions.jobs().addAction(color_menu, "clearUserColor")
        menu.addMenu(color_menu)

        menu.addSeparator()
        self.__menuActions.jobs().addAction(menu, "setMaxRetries")
        if __count == 1:
            self.__menuActions.jobs().addAction(menu, "reorder")
            self.__menuActions.jobs().addAction(menu, "stagger")
        menu.addSeparator()
        if jobType["unpaused"]:
            self.__menuActions.jobs().addAction(menu, "pause")
        if jobType["paused"]:
            self.__menuActions.jobs().addAction(menu, "resume")
        menu.addSeparator()
        if jobType["hasUnsuccessful"]:
            self.__menuActions.jobs().addAction(menu, "retryUnsuccessful").setEnabled(
                jobType["canRetryUnsuccessful"])
        if jobType["hasDead"]:
            self.__menuActions.jobs().addAction(menu, "retryDead")
            self.__menuActions.jobs().addAction(menu, "eatDead")
        if jobType["notEating"]:
            self.__menuActions.jobs().addAction(menu, "autoEatOn")
        if jobType["autoEating"]:
            self.__menuActions.jobs().addAction(menu, "autoEatOff")
        menu.addSeparator()
        if jobType["completed"]:
            self.__menuActions.jobs().addAction(menu, "shutdownIfCompleted")
        self.__menuActions.jobs().addAction(menu, "kill")

        # Dynamically add plugin actions for right-clicked job(s)
        if __selectedObjects:
            # Group plugins by type so we don’t load duplicates
            plugins_by_type = {}
            for job in __selectedObjects:
                for plugin in plugin_loader.load_plugins(job=job, parent=self):
                    plugins_by_type[type(plugin)] = plugin

            for plugin_type, plugin_instance in plugins_by_type.items():
                if plugin_type.__name__ == "Plugin":
                    # Create single action that calls all subprocesses
                    # pylint: disable=protected-access
                    label = plugin_instance._config.get("menu_label", "Unnamed Plugin")
                    action = QtWidgets.QAction(label, self)

                    def make_launch_all(ptype):
                        def launch_all():
                            for job in __selectedObjects:
                                plugin = ptype(job=job, parent=self)
                                plugin.launch_subprocess()
                        return launch_all

                    action.triggered.connect(make_launch_all(plugin_type))
                    menu.addSeparator()
                    menu.addAction(action)
                else:
                    actions = plugin_instance.menuAction()
                    if actions:
                        menu.addSeparator()
                        for action in actions:
                            menu.addAction(action)

        menu.exec_(e.globalPos())

    def actionRemoveSelectedItems(self):
        """Unmonitors selected items"""
        for item in self.selectedItems():
            self.removeItem(item)

    def actionSetUserColor(self, color):
        """Set selected items to have provided background color"""
        for item in self.selectedItems():
            objectKey = cuegui.Utils.getObjectKey(item.rpcObject)
            if color is None and objectKey in self.__userColors:
                self.__userColors.pop(objectKey)
            elif color is not None:
                self.__userColors[objectKey] = color
            item.setUserColor(color)

    def actionSetUserCustomColor(self):
        """Opens a dialog to set a custom RGB color for selected items"""
        dialog = QtWidgets.QDialog(self)
        dialog.setWindowTitle("Set Custom Color (RGB)")
        dialog.setModal(True)

        layout = QtWidgets.QFormLayout()

        # Create spinboxes for RGB values
        r_spinbox = QtWidgets.QSpinBox()
        r_spinbox.setRange(0, 255)
        r_spinbox.setValue(100)

        g_spinbox = QtWidgets.QSpinBox()
        g_spinbox.setRange(0, 255)
        g_spinbox.setValue(100)

        b_spinbox = QtWidgets.QSpinBox()
        b_spinbox.setRange(0, 255)
        b_spinbox.setValue(100)

        # Color preview label
        preview_label = QtWidgets.QLabel()
        preview_label.setMinimumSize(200, 50)
        preview_label.setFrameStyle(QtWidgets.QFrame.Box)
        preview_label.setStyleSheet("background-color: rgb(100, 100, 100);")

        def update_preview():
            r = r_spinbox.value()
            g = g_spinbox.value()
            b = b_spinbox.value()
            preview_label.setStyleSheet(f"background-color: rgb({r}, {g}, {b});")

        r_spinbox.valueChanged.connect(update_preview)
        g_spinbox.valueChanged.connect(update_preview)
        b_spinbox.valueChanged.connect(update_preview)

        layout.addRow("Red (0-255):", r_spinbox)
        layout.addRow("Green (0-255):", g_spinbox)
        layout.addRow("Blue (0-255):", b_spinbox)
        layout.addRow("Preview:", preview_label)

        # Buttons
        button_box = QtWidgets.QDialogButtonBox(
            QtWidgets.QDialogButtonBox.Ok | QtWidgets.QDialogButtonBox.Cancel)
        button_box.accepted.connect(dialog.accept)
        button_box.rejected.connect(dialog.reject)
        layout.addRow(button_box)

        dialog.setLayout(layout)

        if dialog.exec_() == QtWidgets.QDialog.Accepted:
            # Create custom color from RGB values
            custom_color = QtGui.QColor(r_spinbox.value(), g_spinbox.value(), b_spinbox.value())
            self.actionSetUserColor(custom_color)

    def actionEatSelectedItems(self):
        """Eats all dead frames for selected jobs"""
        self.__menuActions.jobs().eatDead()

    def actionRetrySelectedItems(self):
        """Retries all dead frames for selected jobs"""
        self.__menuActions.jobs().retryDead()

    def actionKillSelectedItems(self):
        """Removes selected jobs from cue"""
        self.__menuActions.jobs().kill()

    def actionPauseSelectedItems(self):
        """Pause selected jobs"""
        self.__menuActions.jobs().pause()

    def actionResumeSelectedItems(self):
        """Resume selected jobs"""
        self.__menuActions.jobs().resume()

    def updateRequest(self):
        """If sufficient time has passed since last update, call _update"""
        self.ticksWithoutUpdate = 999

    def _getUpdate(self):
        """Gets the currently monitored jobs from the cuebot. Will also load
        any of the users jobs if self.__loadMine is True
        @return: dict of updated jobs
        @rtype:  dict<class.id: job>"""
        try:
            jobs = {}
            finished_jobs = {}  # Track finished jobs to verify they still exist

            # TODO: When getJobs is fixed to allow MatchAny, this can be updated to use one call
            monitored_proxies = []
            for item in list(self._items.values()):
                objectKey = cuegui.Utils.getObjectKey(item.rpcObject)
                if item.rpcObject.data.state == opencue.api.job_pb2.FINISHED:
                    # Track finished jobs - verify they still exist
                    finished_jobs[objectKey] = item.rpcObject
                    monitored_proxies.append(objectKey)
                else:
                    # Gather list of all other jobs to update
                    monitored_proxies.append(objectKey)

            # Refresh the dependent proxies for the next update
            for job, dependents in iteritems(self.__dependentJobs):
                ids = [d.id() for d in dependents]
                # If the job has no dependents, then ids is an empty list,
                # The getJobs call returns every job on the cue when called
                # an empty list for the id argument!
                if not ids:
                    continue
                tmp = opencue.api.getJobs(id=ids, include_finished=True)
                self.__dependentJobs[job] = tmp

            if self.__loadMine:
                # This auto-loads all the users jobs
                for job in opencue.api.getJobs(user=[cuegui.Utils.getUsername()]):
                    self.addJob(job)

                # Prune the users jobs from the remaining proxies to update
                for proxy, job in list(jobs.items()):
                    if proxy in monitored_proxies:
                        monitored_proxies.remove(proxy)

            if monitored_proxies:
                # Batch fetch jobs to improve performance
                batch_size = 50  # Fetch in smaller batches to avoid timeouts
                for i in range(0, len(monitored_proxies), batch_size):
                    batch = monitored_proxies[i:i + batch_size]
                    for job in opencue.api.getJobs(
                            id=[proxyId.split('.')[-1] for proxyId in batch],
                            include_finished=True):
                        objectKey = cuegui.Utils.getObjectKey(job)
                        jobs[objectKey] = job

            # Check for finished jobs that no longer exist (archived/deleted)
            for objectKey, job in finished_jobs.items():
                if objectKey not in jobs:
                    # Job no longer exists - emit signal for batch notification
                    self.app.job_not_found.emit(job)

        except opencue.exception.CueException as e:
            list(map(logger.warning, cuegui.Utils.exceptionOutput(e)))
            return None

        return jobs

    def _processUpdate(self, work, rpcObjects):
        if rpcObjects is None:
            return

        self._itemsLock.lockForWrite()

        # include rpcObjects from self._items that are not in rpcObjects
        for proxy, item in list(self._items.items()):
            if not proxy in rpcObjects:
                rpcObjects[proxy] = item.rpcObject
        # pylint: disable=too-many-nested-blocks
        try:
            selectedKeys = [
                cuegui.Utils.getObjectKey(item.rpcObject) for item in self.selectedItems()]
            scrolled = self.verticalScrollBar().value()
            expanded = [cuegui.Utils.getObjectKey(item.rpcObject)
                        for item in self._items.values() if item.isExpanded()]

            # Store the creation time for the current item
            for item in list(self._items.values()):
                self.__jobTimeLoaded[cuegui.Utils.getObjectKey(item.rpcObject)] = item.created
            # Store the creation time for the dependent jobs
            for item in self._dependent_items.values():
                self.__jobTimeLoaded[cuegui.Utils.getObjectKey(item.rpcObject)] = item.created

            # Save expansion state of current group items
            for group_key, group_item in self.__groupItems.items():
                self.__groupExpansionState[group_key] = group_item.isExpanded()

            # Save expansion state for dependent mode items
            if self.__groupByMode == "Dependent":
                for proxy, item in self._items.items():
                    self.__groupExpansionState[proxy] = item.isExpanded()

            self._items = {}
            self._dependent_items = {}
            self.__groupItems = {}
            self.clear()

            for proxy, job in iteritems(rpcObjects):
                # Skip jobs that were recently marked as not found
                if proxy in self.__notifiedJobsNotFound:
                    continue
                # Handle different grouping modes
                if self.__groupByMode == "Clear":
                    # No grouping - flat list
                    self._items[proxy] = JobWidgetItem(job,
                                                       self.invisibleRootItem(),
                                                       self.__jobTimeLoaded.get(proxy, None))

                elif self.__groupByMode == "Show-Shot":
                    # Group by show-shot
                    job_name = job.data.name
                    parts = job_name.split("-")
                    if len(parts) >= 2:
                        show = parts[0]
                        shot = parts[1]
                        group_key = f"{show}-{shot}"

                        # Create or get group parent item
                        if group_key not in self.__groupItems:
                            self.__groupItems[group_key] = GroupWidgetItem(
                                group_key, self.invisibleRootItem(), "show-shot")
                            # Restore expansion state or default to expanded
                            is_expanded = self.__groupExpansionState.get(group_key, True)
                            self.__groupItems[group_key].setExpanded(is_expanded)

                        # Add job as child of group
                        self._items[proxy] = JobWidgetItem(job,
                                                          self.__groupItems[group_key],
                                                          self.__jobTimeLoaded.get(proxy, None))
                    else:
                        # Can't parse show-shot, add to root
                        self._items[proxy] = JobWidgetItem(job,
                                                          self.invisibleRootItem(),
                                                          self.__jobTimeLoaded.get(proxy, None))

                elif self.__groupByMode == "Show-Shot-Username":
                    # Group by show-shot-username
                    job_name = job.data.name
                    parts = job_name.split("-")
                    if len(parts) >= 2:
                        show = parts[0]
                        shot = parts[1]
                        # Extract username from the rest
                        if len(parts) >= 3:
                            rest = "-".join(parts[2:])
                            username_parts = rest.split("_")
                            if username_parts:
                                username = username_parts[0]
                            else:
                                username = "unknown"
                        else:
                            username = "unknown"

                        group_key = f"{show}-{shot}-{username}"

                        # Create or get group parent item
                        if group_key not in self.__groupItems:
                            self.__groupItems[group_key] = GroupWidgetItem(
                                group_key, self.invisibleRootItem(), "show-shot-username")
                            # Restore expansion state or default to expanded
                            is_expanded = self.__groupExpansionState.get(group_key, True)
                            self.__groupItems[group_key].setExpanded(is_expanded)

                        # Add job as child of group
                        self._items[proxy] = JobWidgetItem(job,
                                                          self.__groupItems[group_key],
                                                          self.__jobTimeLoaded.get(proxy, None))
                    else:
                        # Can't parse show-shot-username, add to root
                        self._items[proxy] = JobWidgetItem(job,
                                                          self.invisibleRootItem(),
                                                          self.__jobTimeLoaded.get(proxy, None))

                elif self.__groupByMode == "Dependent":
                    # Dependent mode - group by job dependencies
                    # Only show jobs that are NOT dependents of other jobs as root items
                    if proxy not in self.__reverseDependents:
                        self._items[proxy] = JobWidgetItem(job,
                                                           self.invisibleRootItem(),
                                                           self.__jobTimeLoaded.get(proxy, None))
                        dependent_jobs = self.__dependentJobs.get(proxy, [])
                        for djob in dependent_jobs:
                            item = JobWidgetItem(djob,
                                                 self._items[proxy],
                                                 self.__jobTimeLoaded.get(proxy, None))
                            dkey = cuegui.Utils.getObjectKey(djob)
                            self._dependent_items[dkey] = item
                            if dkey in self.__userColors:
                                self._dependent_items[dkey].setUserColor(
                                               self.__userColors[dkey])

                        # Restore expansion state or default to collapsed to show grouping
                        is_expanded = self.__groupExpansionState.get(proxy, False)
                        self._items[proxy].setExpanded(is_expanded)
                    # If this is a dependent job, skip adding it as a root item
                    # (it will be added as a child of its parent job above)

                if proxy in self.__userColors:
                    self._items[proxy].setUserColor(self.__userColors[proxy])

            self.verticalScrollBar().setRange(scrolled, len(rpcObjects.keys()) - scrolled)
            list(map(lambda key: self._items[key].setSelected(True),
                     [key for key in selectedKeys if key in self._items]))
            list(self._items[key].setExpanded(True) for key in expanded if key in self._items)
        except opencue.exception.CueException as e:
            list(map(logger.warning, cuegui.Utils.exceptionOutput(e)))
        finally:
            self._itemsLock.unlock()


class JobWidgetItem(cuegui.AbstractWidgetItem.AbstractWidgetItem):
    """Represents a job entry in the CueJobTreeWidget."""

    __initialized = False
    __commentIcon = None
    __eatIcon = None
    __backgroundColor = None
    __foregroundColor = None
    __pausedColor = None
    __dyingColor = None
    __finishedColor = None
    __newJobColor = None
    __newJobFont = None
    __centerAlign = None
    __type = None
    __userColor = None

    # pylint: disable=protected-access
    def __init__(self, rpcObject, parent, created):
        if not self.__initialized:
            if cuegui.Style.ColorTheme is None:
                cuegui.Style.init()
            self.__class__.__initialized = True
            self.__class__.__commentIcon = QtGui.QIcon(":comment.png")
            self.__class__.__eatIcon = QtGui.QIcon(":eat.png")
            self.__class__.__backgroundColor = cuegui.app().palette().color(QtGui.QPalette.Base)
            self.__class__.__foregroundColor = cuegui.Style.ColorTheme.COLOR_JOB_FOREGROUND
            self.__class__.__pausedColor = cuegui.Style.ColorTheme.COLOR_JOB_PAUSED_BACKGROUND
            self.__class__.__dyingColor = cuegui.Style.ColorTheme.COLOR_JOB_DYING_BACKGROUND
            self.__class__.__finishedColor = cuegui.Style.ColorTheme.COLOR_JOB_FINISHED_BACKGROUND
            self.__class__.__newJobColor = QtGui.QColor(255, 255, 255)
            __font = QtGui.QFont("Luxi Sans", -1, QtGui.QFont.Bold)
            __font.setUnderline(True)
            self.__class__.__newJobFont = __font
            self.__class__.__centerAlign = QtCore.Qt.AlignCenter
            self.__class__.__type = cuegui.Constants.TYPE_JOB

        # Keeps time when job was first loaded
        self.created = created or time.time()

        cuegui.AbstractWidgetItem.AbstractWidgetItem.__init__(
            self, cuegui.Constants.TYPE_JOB, rpcObject, parent)

    def setUserColor(self, color):
        """Sets the color scheme."""
        self.__userColor = color

    def data(self, col, role):
        if role == QtCore.Qt.DisplayRole:
            return self.column_info[col][cuegui.Constants.COLUMN_INFO_DISPLAY](self.rpcObject)

        if role == QtCore.Qt.ForegroundRole:
            if col == 0:
                if self.created > time.time() - 5:
                    return self.__newJobColor
            return self.__foregroundColor

        if role == QtCore.Qt.BackgroundRole and col == COLUMN_STATE:
            if self.rpcObject.data.state == opencue.api.job_pb2.FINISHED:
                return self.__finishedColor
            if self.rpcObject.data.is_paused:
                return self.__pausedColor
            if self.rpcObject.data.job_stats.dead_frames:
                return self.__dyingColor
            return self.__backgroundColor
        if role == QtCore.Qt.BackgroundRole and self.__userColor:
            return self.__userColor

        if role == QtCore.Qt.FontRole and col == COLUMN_NAME:
            if self.created > time.time() - 5:
                return self.__newJobFont

        elif role == QtCore.Qt.TextAlignmentRole and col == COLUMN_STATE:
            return self.__centerAlign

        elif role == QtCore.Qt.DecorationRole:
            if col == COLUMN_COMMENT and self.rpcObject.isCommented():
                return self.__commentIcon
            if col == COLUMN_AUTOEAT and self.rpcObject.isAutoEating():
                return self.__eatIcon

        elif role == QtCore.Qt.UserRole:
            return self.__type

        elif role == QtCore.Qt.UserRole + 1:
            return self.rpcObject.frameStateTotals()

        elif role == QtCore.Qt.UserRole + 2:
            return self.rpcObject.state()

        elif role == QtCore.Qt.UserRole + 3:
            return self.rpcObject.isPaused()

        return cuegui.Constants.QVARIANT_NULL


class GroupWidgetItem(QtWidgets.QTreeWidgetItem):
    """Represents a group parent item in the JobMonitorTree."""

    def __init__(self, group_name, parent, group_type):
        """Initialize a group widget item.
        @param group_name: The name of the group (e.g., "show-shot" or "show-shot-username")
        @param parent: The parent item
        @param group_type: Type of grouping ("show-shot" or "show-shot-username")
        """
        QtWidgets.QTreeWidgetItem.__init__(self, parent)
        self.group_name = group_name
        self.group_type = group_type
        self.setText(0, group_name)

        # Set bold font for group headers
        font = QtGui.QFont()
        font.setBold(True)
        self.setFont(0, font)

        # Make group headers non-selectable
        self.setFlags(self.flags() & ~QtCore.Qt.ItemIsSelectable)

    def data(self, col, role):
        """Return data for the given column and role."""
        if role == QtCore.Qt.DisplayRole:
            if col == 0:
                return self.group_name
            return ""

        if role == QtCore.Qt.FontRole and col == 0:
            font = QtGui.QFont()
            font.setBold(True)
            return font

        # Let the parent handle all other roles (including selection colors)
        return QtWidgets.QTreeWidgetItem.data(self, col, role)
