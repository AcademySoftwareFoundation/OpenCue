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

# pylint: disable=consider-using-generator

"""Provides actions and functions for right click menu items."""


from __future__ import absolute_import
from __future__ import division
from __future__ import print_function


from builtins import filter
from builtins import str
from builtins import object
import os
import getpass
import glob
import subprocess
import time

from qtpy import QtGui
from qtpy import QtWidgets

import opencue_proto.job_pb2
from opencue_proto import limit_pb2
import FileSequence
import opencue
import opencue.wrappers.depend

# pylint: disable=cyclic-import
import cuegui.Action
import cuegui.ActionRunner
import cuegui.Comments
import cuegui.Constants
import cuegui.CreatorDialog
import cuegui.CueJobMonitorTree
import cuegui.DependDialog
import cuegui.DependWizard
import cuegui.EmailDialog
import cuegui.FilterDialog
import cuegui.GroupDialog
import cuegui.LayerDialog
import cuegui.LimitDialogs
import cuegui.LocalBooking
import cuegui.Logger
import cuegui.PreviewWidget
import cuegui.RequestCoresDialog
import cuegui.ProcChildren
import cuegui.ServiceDialog
import cuegui.ShowDialog
import cuegui.SubscribeToJobDialog
import cuegui.TasksDialog
import cuegui.UnbookDialog
import cuegui.Utils

from cuegui.cueguiplugin import loader as plugin_loader


logger = cuegui.Logger.getLogger(__file__)

TITLE = 0
TOOLTIP = 1
ICON = 2
DEFAULT_JOB_KILL_REASON = "Manual Job Kill Request in Cuegui by " + getpass.getuser()
DEFAULT_FRAME_KILL_REASON = "Manual Frame(s) Kill Request in Cuegui by " + getpass.getuser()

# pylint: disable=missing-function-docstring,unused-argument


def _describe(rpcObject):
    """Returns a name for the object to use in messages."""
    data = getattr(rpcObject, "data", None)
    return getattr(data, "name", None) or str(rpcObject)


class AbstractActions(object):
    """Parent class for all job-specific actions classes."""

    __iconCache = {}

    # Template for permission alert messages
    USER_INTERACTION_PERMISSIONS = "You do not have permissions to {0} owned by {1}" \
        "\n\nJob actions can still be enabled at File > Enable Job Interaction," \
        " but caution is advised."

    def __init__(self, caller, updateCallable, selectedRpcObjectsCallable, sourceCallable):
        self._caller = caller
        self.__selectedRpcObjects = selectedRpcObjectsCallable
        self._getSource = sourceCallable
        self._update = updateCallable
        self.app = cuegui.app()

        self.__actionCache = {}

    def _getSelected(self, rpcObjects):
        if rpcObjects:
            return rpcObjects
        return self.__selectedRpcObjects()

    def _getOnlyJobObjects(self, rpcObjects):
        return list(filter(cuegui.Utils.isJob, self._getSelected(rpcObjects)))

    def _getOnlyLayerObjects(self, rpcObjects):
        return list(filter(cuegui.Utils.isLayer, self._getSelected(rpcObjects)))

    def _getOnlyFrameObjects(self, rpcObjects):
        return list(filter(cuegui.Utils.isFrame, self._getSelected(rpcObjects)))

    def _getOnlyShowObjects(self, rpcObjects):
        return list(filter(cuegui.Utils.isShow, self._getSelected(rpcObjects)))

    def _getOnlyRootGroupObjects(self, rpcObjects):
        return list(filter(cuegui.Utils.isRootGroup, self._getSelected(rpcObjects)))

    def _getOnlyGroupObjects(self, rpcObjects):
        return list(filter(cuegui.Utils.isGroup, self._getSelected(rpcObjects)))

    def _getOnlyHostObjects(self, rpcObjects):
        return list(filter(cuegui.Utils.isHost, self._getSelected(rpcObjects)))

    def _getOnlyProcObjects(self, rpcObjects):
        return list(filter(cuegui.Utils.isProc, self._getSelected(rpcObjects)))

    def _getOnlyTaskObjects(self, rpcObjects):
        return list(filter(cuegui.Utils.isTask, self._getSelected(rpcObjects)))

    def createAction(self, menu, title, tip=None, callback=None, icon=None):
        """Creates a context menu action."""
        if not tip:
            tip = title
        menu.addAction(cuegui.Action.create(menu, title, tip, callback, icon))

    def addAction(self, menu, actionName, callback = None):
        """Adds the requested menu item to the menu.

        @param menu: The menu that the action will be added to
        @type  menu: QMenu
        @param actionName: The name of the action to add to the menu
        @type  actionName: str
        @param callback: The function that should be called when the action is
                         selected. If not provided, the default function with
                         the same name as the action will be used
        @type  callback: callable"""
        # If the user provides a callable, use it, otherwise use the default
        # Add the action with the proper settings to the menu

        # Uses a cache to only create actions once
        key = (actionName, callback)
        if key not in self.__actionCache:
            info = getattr(self, "%s_info" % actionName)

            # Uses a cache to only load icons once
            if isinstance(info[ICON], QtGui.QColor):
                # QColor objects are not hashable
                icon_key = info[TITLE]
            else:
                icon_key = info[ICON]
            if icon_key not in self.__iconCache:
                # pylint: disable=unidiomatic-typecheck
                if type(info[ICON]) is QtGui.QColor:
                    pixmap = QtGui.QPixmap(100, 100)
                    pixmap.fill(info[ICON])
                    self.__iconCache[icon_key] = QtGui.QIcon(pixmap)
                else:
                    self.__iconCache[icon_key] = QtGui.QIcon(":%s.png" % info[ICON])

            action = QtWidgets.QAction(self.__iconCache[icon_key], info[TITLE], self._caller)
            if info[TOOLTIP]:
                action.setToolTip(info[TOOLTIP])

            if not callback:
                callback = actionName
            if isinstance(callback, str):
                callback = getattr(self, callback)

            action.triggered.connect(callback)  # pylint: disable=no-member
            self.__actionCache[key] = action

        menu.addAction(self.__actionCache[key])
        return self.__actionCache[key]

    def _showStatus(self, message):
        """Shows a message on the status bar of the window the actions belong to."""
        try:
            window = self._caller.window()
        except (AttributeError, RuntimeError):
            return
        showStatusBarMessage = getattr(window, "showStatusBarMessage", None)
        if callable(showStatusBarMessage):
            showStatusBarMessage(message)

    def _runAction(self, title, objects, call, update=True):
        """Calls call(obj) for every object, in order, off the GUI thread.

        A slow or unreachable Cuebot then does not freeze the GUI. Failures do
        not stop the remaining calls; they are reported together, on the GUI
        thread, once all calls are done. The post-action refresh runs after
        that, so it sees the result of the calls.

        @type  title: str
        @param title: what is being done, e.g. "Pause jobs"
        @type  objects: list
        @param objects: the objects to act on
        @type  call: callable
        @param call: called with each object; runs off the GUI thread
        @type  update: bool
        @param update: whether to refresh the caller once done"""
        objects = list(objects)
        if not objects:
            return
        self._showStatus("%s (%d)..." % (title, len(objects)))

        def work():
            errors = []
            for obj in objects:
                try:
                    call(obj)
                # Report every failure, not only CueExceptions, as they would
                # otherwise be lost on the worker thread.
                # pylint: disable=broad-except
                except Exception as e:
                    logger.warning("%s failed for %s", title, _describe(obj), exc_info=True)
                    errors.append("%s: %s" % (_describe(obj), e))
            return errors

        def done(errors, error):
            if error is not None:
                errors = [str(error)]
            if errors:
                self._showStatus("%s: %d failed" % (title, len(errors)))
                QtWidgets.QMessageBox.critical(
                    self._caller if isinstance(self._caller, QtWidgets.QWidget) else None,
                    "%s failed" % title, "\n".join(errors), QtWidgets.QMessageBox.Ok)
            else:
                self._showStatus("%s: done" % title)
            if update:
                self._update()

        cuegui.ActionRunner.submit(work, done, title)

    def cuebotCall(self, functionToCall, errorMessageTitle, *args):
        """Makes the given call to the Cuebot, displaying exception info if needed.

        @type  functionToCall: function
        @param functionToCall: The cuebot function to call.
        @type  errorMessageTitle: string
        @param errorMessageTitle: The text to display in the title of the error
                                  message box.
        @type  args: list
        @param args: The arguments to pass to the callable
        @rtype:  callable return type
        @return: Returns any results from the callable or None on exception"""
        try:
            return functionToCall(*args)
        except opencue.exception.CueException as e:
            logger.exception('Failed Cuebot call')
            QtWidgets.QMessageBox.critical(self._caller,
                                           errorMessageTitle,
                                           str(e),
                                           QtWidgets.QMessageBox.Ok)
            return None

    def getText(self, title, body, default):
        """Prompts the user for text input.

        @type  title: string
        @param title: The title to display in the input dialog
        @type  body: string
        @param body: The text to display in the input dialog
        @type  default: string
        @param default: The default text to provide in the input dialog
        @rtype: tuple(str, bool)
        @return: (input, choice)"""
        (user_input, choice) = QtWidgets.QInputDialog.getText(
            self._caller, title, body, QtWidgets.QLineEdit.Normal, default)
        return str(user_input), choice


class JobActions(AbstractActions):
    """Actions for jobs."""

    def __init__(self, *args):
        """
        Initialize JobActions and load associated plugins if a job source is available.

        The plugin loading mechanism uses a double-callable pattern:
        - `self._getSource` is expected to return a function
        - that function is then called to retrieve the actual job object.

        Plugins are loaded and initialized only if a valid job is retrieved.
        """
        super().__init__(*args)
        self._pluginActions = []

        # Attempt to retrieve the job object from the callable chain
        source = None
        try:
            if callable(self._getSource):
                maybe_func = self._getSource()
                if callable(maybe_func):
                    source = maybe_func()
        except Exception as e:
            # Optional: log if needed
            logger.warning("Failed to resolve plugin source: %s", e)

        # Load plugins only if source is valid
        if source:
            self._pluginActions = plugin_loader.load_plugins(job=source, parent=self._caller)

    def addPluginActions(self, menu):
        """
        Add plugin-defined actions to the given context menu.

        Args:
            menu (QMenu): The Qt menu to which plugin actions will be appended.
        """
        for plugin in self._pluginActions:
            actions = plugin.menuAction()
            if not actions:
                continue
            if isinstance(actions, list):
                for action in actions:
                    menu.addAction(action)
            else:
                menu.addAction(actions)

    unmonitor_info = ["Unmonitor", "Unmonitor selected jobs", "eject"]

    def unmonitor(self, rpcObjects=None):
        self._caller.actionRemoveSelectedItems()

    view_info = ["View Job", None, "view"]

    def view(self, rpcObjects=None):
        for job in self._getOnlyJobObjects(rpcObjects):
            self.app.view_object.emit(job)

    viewDepends_info = ["&View Dependencies...", None, "log"]

    def viewDepends(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)

        cuegui.DependDialog.DependDialog(jobs[0], self._caller).show()

    emailArtist_info = ["Email Artist...", None, "mail"]

    def emailArtist(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            cuegui.EmailDialog.EmailDialog(jobs, self._caller).show()

    subscribeToJob_info = ["Subscribe to job", None, "mail"]

    def subscribeToJob(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            # Dialog to ask for email. Use show PST email as default
            cuegui.SubscribeToJobDialog.SubscribeToJobDialog(jobs, self._caller).show()

    requestCores_info = ["Request Cores...", None, "mail"]

    def requestCores(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            cuegui.RequestCoresDialog.RequestCoresDialog(jobs[0], self._caller).show()

    setMinCores_info = ["Set Minimum Cores...", "Set Job(s) Minimum Cores", "configure"]

    def setMinCores(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            current = max([job.data.min_cores for job in jobs])
            title = "Set Minimum Cores"
            body = "Please enter the new minimum cores value:"
            (value, choice) = QtWidgets.QInputDialog.getDouble(self._caller,
                                                               title, body,
                                                               current,
                                                               0, 50000, 0)
            if choice:
                self._runAction("Set minimum cores", jobs,
                                lambda job: job.setMinCores(float(value)))

    setMaxCores_info = ["Set Maximum Cores...", "Set Job(s) Maximum Cores", "configure"]

    def setMaxCores(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            current = max([job.data.max_cores for job in jobs])
            title = "Set Maximum Cores"
            body = "Please enter the new maximum cores value:"
            (value, choice) = QtWidgets.QInputDialog.getDouble(self._caller,
                                                               title, body,
                                                               current,
                                                               0, 50000, 0)
            if choice:
                self._runAction("Set maximum cores", jobs,
                                lambda job: job.setMaxCores(float(value)))

    def canSetMaxSlots(self, rpcObjects=None):
        """Returns True unless a selected job comes from a Cuebot that predates
        slot-based booking, which has no call to set the limit."""
        jobs = self._getOnlyJobObjects(rpcObjects)
        return all(job.data.HasField("max_slots") for job in jobs)

    setMaxSlots_info = ["Set Maximum Slots...", "Set Job(s) Maximum Slots", "configure"]

    def setMaxSlots(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            current = max([cuegui.Utils.getSlotLimit(job.data, "max_slots") for job in jobs])
            title = "Set Maximum Slots"
            body = "Please enter the new maximum slots value for the slot-based layers:\n" \
                   "-1 = unlimited, 0 = reject all slot work"
            (value, choice) = QtWidgets.QInputDialog.getInt(self._caller,
                                                            title, body,
                                                            current,
                                                            -1, cuegui.Constants.QT_MAX_INT, 1)
            if choice:
                self._runAction("Set maximum slots", jobs,
                                lambda job: job.setMaxSlots(int(value)))

    setMinGpus_info = ["Set Minimum Gpus...", "Set Job(s) Minimum Gpus", "configure"]
    def setMinGpus(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            current = max([job.data.min_gpus for job in jobs])
            title = "Set Minimum Gpus"
            body = "Please enter the new minimum gpus value:"
            (value, choice) = QtWidgets.QInputDialog.getInt(self._caller,
                                                               title, body,
                                                               current,
                                                               0, 500, 0)
            if choice:
                self._runAction("Set minimum GPUs", jobs,
                                lambda job: job.setMinGpus(int(value)))

    setMaxGpus_info = ["Set Maximum Gpus...", "Set Job(s) Maximum Gpus", "configure"]
    def setMaxGpus(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            current = max([job.data.max_gpus for job in jobs])
            title = "Set Maximum Gpus"
            body = "Please enter the new maximum gpus value:"
            (value, choice) = QtWidgets.QInputDialog.getInt(self._caller,
                                                               title, body,
                                                               current,
                                                               0, 500, 0)
            if choice:
                self._runAction("Set maximum GPUs", jobs,
                                lambda job: job.setMaxGpus(int(value)))

    setPriority_info = ["Set Priority...", None, "configure"]

    def setPriority(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            current = max([job.data.priority for job in jobs])
            title = "Set Priority"
            body = "Please enter the new priority value:"
            (value, choice) = QtWidgets.QInputDialog.getInt(self._caller,
                                                            title, body,
                                                            current,
                                                            0, 1000000, 1)
            if choice:
                self._runAction("Set priority", jobs,
                                lambda job: job.setPriority(int(value)))

    setMaxRetries_info = ["Set Max Retries...", None, "configure"]

    def setMaxRetries(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            title = "Set Max Retries"
            body = ('Please enter the number of retries that a frame should be '
                    'allowed before it becomes dead:')
            (value, choice) = QtWidgets.QInputDialog.getInt(self._caller,
                                                            title, body,
                                                            0, 0, 10, 1)
            if choice:
                self._runAction("Set max retries", jobs,
                                lambda job: job.setMaxRetries(int(value)))

    pause_info = ["&Pause", None, "pause"]

    def pause(self, rpcObjects=None):
        """pause selected jobs"""
        self._runAction("Pause jobs", self._getOnlyJobObjects(rpcObjects),
                        lambda job: job.pause())

    resume_info = ["&Unpause", None, "unpause"]

    def resume(self, rpcObjects=None):
        """resume selected jobs"""
        self._runAction("Unpause jobs", self._getOnlyJobObjects(rpcObjects),
                        lambda job: job.resume())

    shutdownIfCompleted_info = [
        "Shutdown If &Completed",
        "Finish jobs that have no frames left to run but are still in the cue",
        "markdone"]

    def shutdownIfCompleted(self, rpcObjects=None):
        jobs = [job for job in self._getOnlyJobObjects(rpcObjects)
                if cuegui.Utils.isJobCompleted(job)]
        if not jobs:
            return
        msg = ("These jobs have no frames left to run but have not left the cue.\n\n"
               "Cuebot will check each one again and finish only those that are "
               "actually complete. No running frames are stopped.")
        if cuegui.Utils.questionBoxYesNo(self._caller, "Shutdown completed jobs?", msg,
                                         [job.data.name for job in jobs]):
            blocked_job_owners = []
            authorized_jobs = []
            for job in jobs:
                if not cuegui.Utils.isPermissible(job):
                    blocked_job_owners.append(job.username())
                else:
                    authorized_jobs.append(job)
            self._runAction("Shutdown completed jobs", authorized_jobs,
                            lambda job: job.shutdownIfCompleted())
            if blocked_job_owners:
                cuegui.Utils.showErrorMessageBox(
                    AbstractActions.USER_INTERACTION_PERMISSIONS.format(
                        "shutdown some of the selected jobs",
                        ", ".join(blocked_job_owners)))

    kill_info = ["&Kill", None, "kill"]

    def kill(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            msg = ("Are you sure you want to kill these jobs?\n\n"
                   "** Note: This will stop all running frames and "
                   "permanently remove the jobs from the cue. "
                   "The jobs will NOT be able to return once killed.")
            if cuegui.Utils.questionBoxYesNo(self._caller, "Kill jobs?", msg,
                                             [job.data.name for job in jobs]):
                blocked_job_owners = []
                authorized_jobs = []
                for job in jobs:
                    # check permissions
                    if not cuegui.Utils.isPermissible(job):
                        blocked_job_owners.append(job.username())
                    else:
                        authorized_jobs.append(job)
                if authorized_jobs:
                    self._runAction("Kill jobs", authorized_jobs,
                                    lambda job: job.kill(reason=DEFAULT_JOB_KILL_REASON))
                    # Queued after the kills, so it runs once they are done.
                    self.killDependents(authorized_jobs)
                if blocked_job_owners:
                    cuegui.Utils.showErrorMessageBox(
                        AbstractActions.USER_INTERACTION_PERMISSIONS.format(
                            "kill some of the selected jobs",
                            ", ".join(blocked_job_owners)))

    def killDependents(self, jobs):
        """Looks up the jobs depending on the given jobs off the GUI thread,
        then asks whether to kill them or to drop their dependencies."""
        def done(dependents, error):
            if error is not None:
                logger.warning("Failed to look up depending jobs: %s", error)
                return
            if dependents:
                self.__killOrReleaseDependents(dependents)

        cuegui.ActionRunner.submit(lambda: self.getRecursiveDependentJobs(jobs), done,
                                   "Looking up depending jobs")

    def __killOrReleaseDependents(self, dependents):
        if cuegui.Utils.questionBoxYesNo(self._caller,
                                  "Kill depending jobs?",
                                  "The jobs have been killed. "
                                  "Do you want to kill %s jobs that depend on it?" %
                                  len(dependents),
                                  sorted([dep.name() for dep in dependents])):
            self._runAction("Kill depending jobs", dependents,
                            lambda job: job.kill(reason=DEFAULT_JOB_KILL_REASON))
        else:
            # Drop only direct dependents.
            self._runAction("Drop dependencies on killed jobs", dependents,
                            self.dropJobsDependingOnThis)

    def getRecursiveDependentJobs(self, jobs, seen=None, active_only=True):
        seen = set() if seen is None else seen
        dependents = []
        if not jobs:
            return dependents
        for job in jobs:
            for dep in self.getExternalDependentNames(job, active_only):
                if dep.data.name not in seen:
                    dependents.append(dep)
                    seen.add(dep.data.name)
        return dependents + self.getRecursiveDependentJobs(dependents,
                                                           seen,
                                                           active_only)

    def getExternalDependentNames(self, job, active_only=True):
        # pylint: disable=consider-using-set-comprehension
        job_names = set([dep.dependErJob()
                         for dep in job.getWhatDependsOnThis()
                         if (not dep.isInternal())
                         and (dep.isActive() if active_only else True)])

        return [self.getJobByName(job_name) for job_name in job_names]

    def getJobByName(self, job_name):
        jobs = opencue.api.getJobs(substr=[job_name], include_finished=True)
        if not jobs:
            raise Exception("Job %s not found" % job_name)
        return jobs[0]

    def dropJobsDependingOnThis(self, job):
        for dep in job.getWhatDependsOnThis():
            if not dep.isInternal():
                job = self.getJobByName(dep.dependOnJob())
                job.dropDepends(opencue.wrappers.depend.Depend.DependTarget.EXTERNAL)

    eatDead_info = ["Eat dead frames", None, "eat"]

    def eatDead(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                             "Eat all DEAD frames in selected jobs?",
                                             [job.data.name for job in jobs]):
                blocked_job_owners = []
                authorized_jobs = []
                for job in jobs:
                    # check permissions
                    if not cuegui.Utils.isPermissible(job):
                        blocked_job_owners.append(job.username())
                    else:
                        authorized_jobs.append(job)
                self._runAction("Eat dead frames", authorized_jobs,
                                lambda job: job.eatFrames(state=[opencue_proto.job_pb2.DEAD]))
                if blocked_job_owners:
                    cuegui.Utils.showErrorMessageBox(
                        AbstractActions.USER_INTERACTION_PERMISSIONS.format(
                            "eat dead for some of the selected jobs",
                            ", ".join(blocked_job_owners)))

    autoEatOn_info = ["Enable auto eating", None, "eat"]

    def autoEatOn(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            blocked_job_owners = []
            authorized_jobs = []
            for job in jobs:
                if not cuegui.Utils.isPermissible(job):
                    blocked_job_owners.append(job.username())
                else:
                    authorized_jobs.append(job)

            def enableAutoEat(job):
                job.setAutoEat(True)
                job.eatFrames(state=[opencue_proto.job_pb2.DEAD])

            self._runAction("Enable auto eating", authorized_jobs, enableAutoEat)
            if blocked_job_owners:
                cuegui.Utils.showErrorMessageBox(
                    AbstractActions.USER_INTERACTION_PERMISSIONS.format(
                        "enable auto eating frames",
                        ", ".join(blocked_job_owners)))

    autoEatOff_info = ["Disable auto eating", None, "eat"]

    def autoEatOff(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            blocked_job_owners = []
            authorized_jobs = []
            for job in jobs:
                if not cuegui.Utils.isPermissible(job):
                    blocked_job_owners.append(job.username())
                else:
                    authorized_jobs.append(job)
            self._runAction("Disable auto eating", authorized_jobs,
                            lambda job: job.setAutoEat(False))
            if blocked_job_owners:
                cuegui.Utils.showErrorMessageBox(
                    AbstractActions.USER_INTERACTION_PERMISSIONS.format(
                        "disable auto eating frames",
                        ", ".join(blocked_job_owners)))

    retryDead_info = ["Retry dead frames", None, "retry"]

    def retryDead(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            # check permissions
            if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                             "Retry all DEAD frames in selected jobs?",
                                             [job.data.name for job in jobs]):
                blocked_job_owners = []
                authorized_jobs = []
                for job in jobs:
                    if not cuegui.Utils.isPermissible(job):
                        blocked_job_owners.append(job.username())
                    else:
                        authorized_jobs.append(job)
                self._runAction("Retry dead frames", authorized_jobs,
                                lambda job: job.retryFrames(state=[opencue_proto.job_pb2.DEAD]))
                if blocked_job_owners:
                    cuegui.Utils.showErrorMessageBox(
                        AbstractActions.USER_INTERACTION_PERMISSIONS.format(
                            "retry dead for some of the selected jobs",
                            ", ".join(blocked_job_owners)))

    retryUnsuccessful_info = ["Retry unsuccessful frames",
                              "Retry the dead and eaten frames of the selected jobs",
                              "retry"]

    def retryUnsuccessful(self, rpcObjects=None):
        # Jobs with nothing to retry, or whose frames are readonly, are not sent to Cuebot.
        jobs = [job for job in self._getOnlyJobObjects(rpcObjects)
                if cuegui.Utils.hasUnsuccessfulFrames(job)
                and not cuegui.Utils.isFinishedJobReadonly(job)]
        if jobs:
            if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                             "Retry all DEAD and EATEN frames in selected jobs?",
                                             [job.data.name for job in jobs]):
                blocked_job_owners = []
                authorized_jobs = []
                for job in jobs:
                    if not cuegui.Utils.isPermissible(job):
                        blocked_job_owners.append(job.username())
                    else:
                        authorized_jobs.append(job)
                self._runAction("Retry unsuccessful frames", authorized_jobs,
                                lambda job: job.retryFrames(
                                    state=[opencue_proto.job_pb2.DEAD,
                                           opencue_proto.job_pb2.EATEN]))
                if blocked_job_owners:
                    cuegui.Utils.showErrorMessageBox(
                        AbstractActions.USER_INTERACTION_PERMISSIONS.format(
                            "retry unsuccessful frames for some of the selected jobs",
                            ", ".join(blocked_job_owners)))

    dropExternalDependencies_info = ["Drop External Dependencies", None, "kill"]

    def dropExternalDependencies(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                             "Drop all external dependencies in selected jobs?",
                                             [job.data.name for job in jobs]):
                self._runAction("Drop external dependencies", jobs,
                                lambda job: job.dropDepends(opencue.api.depend_pb2.EXTERNAL))

    dropInternalDependencies_info = ["Drop Internal Dependencies", None, "kill"]

    def dropInternalDependencies(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                             "Drop all internal dependencies in selected jobs?",
                                             [job.data.name for job in jobs]):
                self._runAction("Drop internal dependencies", jobs,
                                lambda job: job.dropDepends(opencue.api.depend_pb2.INTERNAL))

    viewComments_info = ["Comments...", None, "comment"]

    def viewComments(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            if not isinstance(jobs, list):
                jobs = [jobs]
            cuegui.Comments.CommentListDialog(jobs, self._caller).show()

    dependWizard_info = ["Dependency &Wizard...", None, "configure"]

    def dependWizard(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            cuegui.DependWizard.DependWizard(self._caller, jobs)

    def __getJobRange(self, job):
        __minRange = []
        __maxRange = []
        for layer in job.getLayers():
            fs = FileSequence.FrameSet(layer.data.range)
            fs.normalize()
            __minRange.append(fs[0])
            __maxRange.append(fs[-1])
        return (min(__minRange), max(__maxRange))

    reorder_info = ["Reorder Frames...", None, "configure"]

    def reorder(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if not jobs:
            return

        __job = jobs[0]
        (__minRange, __maxRange) = self.__getJobRange(__job)

        title = "Reorder %s" % __job.data.name
        body = "What frame range should be reordered?"
        (frame_range, choice) = self.getText(title, body, "%s-%s" % (__minRange, __maxRange))
        if not choice:
            return

        body = "What order should the range %s take?" % frame_range
        items = list(opencue_proto.job_pb2.Order.keys())
        (order, choice) = QtWidgets.QInputDialog.getItem(
            self._caller, title, body, sorted(items), 0, False)
        if not choice:
            return

        self.cuebotCall(
            __job.reorderFrames, "Reorder Frames Failed",
            frame_range, getattr(opencue_proto.job_pb2, str(order)))

    stagger_info = ["Stagger Frames...", None, "configure"]

    def stagger(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if not jobs:
            return

        __job = jobs[0]
        (__minRange, __maxRange) = self.__getJobRange(__job)

        title = "Stagger %s" % __job.data.name
        body = "What frame range should be staggered?"
        (frameRange, choice) = self.getText(title, body, "%s-%s" % (__minRange, __maxRange))
        if not choice:
            return

        body = "What increment should the range %s be staggered?" % frameRange
        (increment, choice) = QtWidgets.QInputDialog.getInt(
            self._caller, title, body, 1, 1, 100000, 1)

        if not choice:
            return

        self.cuebotCall(__job.staggerFrames, "Stagger Frames Failed",
                        frameRange, int(increment))

    unbook_info = ["Unbook Frames...", None, "kill"]

    def unbook(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            dialog = cuegui.UnbookDialog.UnbookDialog(jobs, self._caller)
            dialog.exec_()
            self._update()

    sendToGroup_info = ["Send To Group...", None, "configure"]

    def sendToGroup(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if not jobs:
            return

        title = "Send jobs to group"
        groups = {group.data.name: group for group in opencue.api.findShow(
                                                      jobs[0].data.show).getGroups()}

        body_content = cuegui.CueJobMonitorTree.Body(group_names=[],
                                                     group_ids=[],
                                                     job_names=[job.name() for job in jobs],
                                                     job_ids=jobs)

        dialog = cuegui.CueJobMonitorTree.MoveDialog(title=title,
                                                     text="What group should these jobs move to?",
                                                     event_item=None,
                                                     items=body_content,
                                                     dst_groups=groups,
                                                     send_to_groups=True,
                                                     update_callback=self._update)
        dialog.exec_()

    useLocalCores_info = [
        "Use local cores...", "Set a single job to use the local desktop cores", "configure"]

    def useLocalCores(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            job = jobs[0]
            dialog = cuegui.LocalBooking.LocalBookingDialog(job, self._caller)
            dialog.exec_()

    copyLogFileDir_info = ["Copy log file directory", None, "configure"]

    def copyLogFileDir(self, rpcObjects=None):
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            paths = [job.data.log_dir for job in jobs]
            QtWidgets.QApplication.clipboard().setText(
                " ".join(paths), QtGui.QClipboard.Clipboard)

    copyJobName_info = ["&Copy Job Name", "Copy the job name to clipboard", "copylogpath"]

    def copyJobName(self, rpcObjects=None):
        """Copies the selected job names to the clipboard."""
        jobs = self._getOnlyJobObjects(rpcObjects)
        if jobs:
            names = [job.data.name for job in jobs]
            QtWidgets.QApplication.clipboard().setText(
                " ".join(names), QtGui.QClipboard.Clipboard)

    setUserColor1_info = [
        "Set Color 1 - Dark Blue", "Set user defined background color",
        cuegui.Constants.COLOR_USER_1]

    def setUserColor1(self, rpcObjects=None):
        self._caller.actionSetUserColor(cuegui.Constants.COLOR_USER_1)

    setUserColor2_info = [
        "Set Color 2 - Dark Yellow", "Set user defined background color",
        cuegui.Constants.COLOR_USER_2]

    def setUserColor2(self, rpcObjects=None):
        self._caller.actionSetUserColor(cuegui.Constants.COLOR_USER_2)

    setUserColor3_info = [
        "Set Color 3 - Dark Green", "Set user defined background color",
        cuegui.Constants.COLOR_USER_3]

    def setUserColor3(self, rpcObjects=None):
        self._caller.actionSetUserColor(cuegui.Constants.COLOR_USER_3)

    setUserColor4_info = [
        "Set Color 4 - Dark Brown", "Set user defined background color",
        cuegui.Constants.COLOR_USER_4]

    def setUserColor4(self, rpcObjects=None):
        self._caller.actionSetUserColor(cuegui.Constants.COLOR_USER_4)

    setUserColor5_info = [
        "Set Color 5 - Purple", "Set user defined background color", cuegui.Constants.COLOR_USER_5]

    def setUserColor5(self, rpcObjects=None):
        self._caller.actionSetUserColor(cuegui.Constants.COLOR_USER_5)

    setUserColor6_info = [
        "Set Color 6 - Teal", "Set user defined background color", cuegui.Constants.COLOR_USER_6]

    def setUserColor6(self, rpcObjects=None):
        self._caller.actionSetUserColor(cuegui.Constants.COLOR_USER_6)

    setUserColor7_info = [
        "Set Color 7 - Orange", "Set user defined background color", cuegui.Constants.COLOR_USER_7]

    def setUserColor7(self, rpcObjects=None):
        self._caller.actionSetUserColor(cuegui.Constants.COLOR_USER_7)

    setUserColor8_info = [
        "Set Color 8 - Maroon", "Set user defined background color", cuegui.Constants.COLOR_USER_8]

    def setUserColor8(self, rpcObjects=None):
        self._caller.actionSetUserColor(cuegui.Constants.COLOR_USER_8)

    setUserColor9_info = [
        "Set Color 9 - Forest Green", "Set user defined background color",
        cuegui.Constants.COLOR_USER_9]

    def setUserColor9(self, rpcObjects=None):
        self._caller.actionSetUserColor(cuegui.Constants.COLOR_USER_9)

    setUserColor10_info = [
        "Set Color 10 - Lavender", "Set user defined background color",
        cuegui.Constants.COLOR_USER_10]

    def setUserColor10(self, rpcObjects=None):
        self._caller.actionSetUserColor(cuegui.Constants.COLOR_USER_10)

    setUserColor11_info = [
        "Set Color 11 - Crimson", "Set user defined background color",
        cuegui.Constants.COLOR_USER_11]

    def setUserColor11(self, rpcObjects=None):
        self._caller.actionSetUserColor(cuegui.Constants.COLOR_USER_11)

    setUserColor12_info = [
        "Set Color 12 - Navy", "Set user defined background color", cuegui.Constants.COLOR_USER_12]

    def setUserColor12(self, rpcObjects=None):
        self._caller.actionSetUserColor(cuegui.Constants.COLOR_USER_12)

    setUserColor13_info = [
        "Set Color 13 - Olive", "Set user defined background color", cuegui.Constants.COLOR_USER_13]

    def setUserColor13(self, rpcObjects=None):
        self._caller.actionSetUserColor(cuegui.Constants.COLOR_USER_13)

    setUserColor14_info = [
        "Set Color 14 - Plum", "Set user defined background color", cuegui.Constants.COLOR_USER_14]

    def setUserColor14(self, rpcObjects=None):
        self._caller.actionSetUserColor(cuegui.Constants.COLOR_USER_14)

    setUserColor15_info = [
        "Set Color 15 - Slate", "Set user defined background color", cuegui.Constants.COLOR_USER_15]

    def setUserColor15(self, rpcObjects=None):
        self._caller.actionSetUserColor(cuegui.Constants.COLOR_USER_15)

    setUserCustomColor_info = [
        "Set Custom Color (RGB)...", "Set custom background color using RGB values", None]

    def setUserCustomColor(self, rpcObjects=None):
        self._caller.actionSetUserCustomColor()

    clearUserColor_info = ["Clear", "Clear user defined background color", None]

    def clearUserColor(self, rpcObjects=None):
        self._caller.actionSetUserColor(None)


class LayerActions(AbstractActions):
    """Actions for layers."""

    def __init__(self, *args):
        AbstractActions.__init__(self, *args)

    view_info = ["View Layer", None, "view"]

    def view(self, rpcObjects=None):
        layers = self._getOnlyLayerObjects(rpcObjects)
        if layers:
            self._caller.handle_filter_layers_byLayer.emit([layer.data.name for layer in layers])

    copyLayerName_info = ["&Copy Layer Name", "Copy the layer name to clipboard", "copylogpath"]

    def copyLayerName(self, rpcObjects=None):
        """Copies the selected layer names to the clipboard."""
        layers = self._getOnlyLayerObjects(rpcObjects)
        if layers:
            names = [layer.data.name for layer in layers]
            QtWidgets.QApplication.clipboard().setText(
                " ".join(names), QtGui.QClipboard.Clipboard)

    viewDepends_info = ["&View Dependencies...", None, "log"]

    def viewDepends(self, rpcObjects=None):
        layers = self._getOnlyLayerObjects(rpcObjects)
        cuegui.DependDialog.DependDialog(layers[0], self._caller).show()

    setMinCores_info = [
        "Set Minimum Cores", "Set the number of cores required for this layer", "configure"]

    def setMinCores(self, rpcObjects=None):
        layers = self._getOnlyLayerObjects(rpcObjects)
        if layers:
            current = max([layer.data.min_cores for layer in layers])
            title = "Set minimum number of cores required"
            body = ('Please enter the new minimum number of cores that frames in the '
                    'selected layer(s) should require:')
            (value, choice) = QtWidgets.QInputDialog.getDouble(self._caller,
                                                           title, body,
                                                           current,
                                                           0.01, 64.0, 2)
            if choice:
                for layer in layers:
                    layer.setMinCores(float(value))
                self._update()

    setMinMemoryKb_info = [
        "Set Minimum Memory", "Set the amount of memory required for this layer", "configure"]

    def setMinMemoryKb(self, rpcObjects=None):
        layers = self._getOnlyLayerObjects(rpcObjects)
        if layers:
            current = max([layer.data.min_memory / 1048576 for layer in layers])
            title = "Set minimum amount of memory required"
            body = ('Please enter the new minimum amount of memory in GB that frames '
                    'in the selected layer(s) should require:')
            (value, choice) = QtWidgets.QInputDialog.getDouble(
                self._caller, title, body, current, 0.01, 64.0, 1)
            if choice:
                for layer in layers:
                    layer.setMinMemory(int(value * 1048576))
                self._update()

    setMinGpuMemoryKb_info = [
        "Set Minimum Gpu Memory",
        "Set the amount of Gpu memory required for this layer", "configure"]

    def setMinGpuMemoryKb(self, rpcObjects=None):
        layers = self._getOnlyLayerObjects(rpcObjects)
        if layers:
            current = max([layer.data.min_gpu_memory / 1048576 for layer in layers])
            title = "Set minimum amount of Gpu memory required"
            body = ('Please enter the new minimum amount of Gpu memory in GB that frames '
                    'in the selected layer(s) should require:')
            (value, choice) = QtWidgets.QInputDialog.getDouble(
                self._caller, title, body, current, 0.01, 64.0, 1)
            if choice:
                for layer in layers:
                    layer.setMinGpuMemory(int(value * 1048576))
                self._update()

    useLocalCores_info = [
        "Use local cores...", "Set a single layer to use the local desktop cores.", "configure"]

    def useLocalCores(self, rpcObjects=None):
        layers = self._getOnlyLayerObjects(rpcObjects)
        if layers:
            layer = layers[0]
            dialog = cuegui.LocalBooking.LocalBookingDialog(layer, self._caller)
            dialog.exec_()

    setProperties_info = ["Properties", None, "configure"]

    def setProperties(self, rpcObjects=None):
        layers = self._getOnlyLayerObjects(rpcObjects)
        if layers:
            dialog = cuegui.LayerDialog.LayerPropertiesDialog(layers)
            dialog.exec_()
            self._update()

    setTags_info = ["Set Tags", None, "configure"]

    def setTags(self, rpcObjects=None):
        layers = self._getOnlyLayerObjects(rpcObjects)
        if layers:
            dialog = cuegui.LayerDialog.LayerTagsDialog(layers)
            dialog.exec_()
            self._update()

    setStartAfter_info = [
        "Set Start After...",
        "Defer booking of the selected layers until a chosen time", "configure"]

    def setStartAfter(self, rpcObjects=None):
        layers = self._getOnlyLayerObjects(rpcObjects)
        if layers:
            dialog = cuegui.LayerDialog.LayerStartAfterDialog(layers, self._caller)
            dialog.exec_()
            self._update()

    kill_info = ["&Kill", None, "kill"]

    def kill(self, rpcObjects=None):
        layers = self._getOnlyLayerObjects(rpcObjects)
        if layers:
            #check permissions
            if not cuegui.Utils.isPermissible(self._getSource()):
                cuegui.Utils.showErrorMessageBox(
                    AbstractActions.USER_INTERACTION_PERMISSIONS.format(
                        "kill layers",
                        self._getSource().username()))
            else:
                if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                                 "Kill ALL frames in selected layers?",
                                                 [layer.data.name for layer in layers]):
                    for layer in layers:
                        layer.kill(reason=DEFAULT_FRAME_KILL_REASON)
                    self._update()

    eat_info = ["&Eat", None, "eat"]

    def eat(self, rpcObjects=None):
        layers = self._getOnlyLayerObjects(rpcObjects)
        if layers:
            if not cuegui.Utils.isPermissible(self._getSource()):
                cuegui.Utils.showErrorMessageBox(
                    AbstractActions.USER_INTERACTION_PERMISSIONS.format(
                        "eat layers",
                        self._getSource().username())
                )
            else:
                if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                                 "Eat ALL frames in selected layers?",
                                                 [layer.data.name for layer in layers]):
                    for layer in layers:
                        layer.eat()
                    self._update()

    retry_info = ["&Retry", None, "retry"]

    def retry(self, rpcObjects=None):
        layers = self._getOnlyLayerObjects(rpcObjects)
        if layers:
            if not cuegui.Utils.isPermissible(self._getSource()):
                cuegui.Utils.showErrorMessageBox(
                    AbstractActions.USER_INTERACTION_PERMISSIONS.format(
                        "retry layers",
                        self._getSource().username())
                )
            else:
                if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                                 "Retry ALL frames in selected layers?",
                                                 [layer.data.name for layer in layers]):
                    for layer in layers:
                        layer.retry()
                    self._update()

    retryDead_info = ["Retry dead frames", None, "retry"]

    def retryDead(self, rpcObjects=None):
        layers = self._getOnlyLayerObjects(rpcObjects)
        if layers:
            if not cuegui.Utils.isPermissible(self._getSource()):
                cuegui.Utils.showErrorMessageBox(
                    AbstractActions.USER_INTERACTION_PERMISSIONS.format(
                        "retry dead layers",
                        self._getSource().username())
                )
            else:
                if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                                 "Retry all DEAD frames in selected layers?",
                                                 [layer.data.name for layer in layers]):
                    # The source is the layers' job, so it is not fetched from Cuebot again.
                    self._getSource().retryFrames(layer=[layer.data.name for layer in layers],
                                                  state=[opencue.api.job_pb2.DEAD])
                    self._update()

    retryUnsuccessful_info = ["Retry unsuccessful frames",
                              "Retry the dead and eaten frames of the selected layers",
                              "retry"]

    def retryUnsuccessful(self, rpcObjects=None):
        layers = [layer for layer in self._getOnlyLayerObjects(rpcObjects)
                  if cuegui.Utils.hasUnsuccessfulFrames(layer)]
        if layers:
            if not cuegui.Utils.isPermissible(self._getSource()):
                cuegui.Utils.showErrorMessageBox(
                    AbstractActions.USER_INTERACTION_PERMISSIONS.format(
                        "retry unsuccessful frames in layers",
                        self._getSource().username())
                )
            else:
                if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                                 "Retry all DEAD and EATEN frames in selected "
                                                 "layers?",
                                                 [layer.data.name for layer in layers]):
                    # One call to Cuebot for all the layers, on the source, which is their job.
                    self._getSource().retryFrames(layer=[layer.data.name for layer in layers],
                                                  state=[opencue.api.job_pb2.DEAD,
                                                         opencue.api.job_pb2.EATEN])
                    self._update()

    markdone_info = ["Mark done", None, "markdone"]

    def markdone(self, rpcObjects=None):
        layers = self._getOnlyLayerObjects(rpcObjects)
        if layers:
            if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                             "Mark done ALL frames in selected layers?",
                                             [layer.data.name for layer in layers]):
                for layer in layers:
                    layer.markdone()
                self._update()

    dependWizard_info = ["Dependency &Wizard...", None, "configure"]

    def dependWizard(self, rpcObjects=None):
        layers = self._getOnlyLayerObjects(rpcObjects)
        if layers:
            cuegui.DependWizard.DependWizard(self._caller, [self._getSource()], layers=layers)


    reorder_dispatch_info = ["Reorder Dispatch...", None, "configure"]

    def reorder_dispatch(self, rpcObjects=None):
        layers = self._getOnlyLayerObjects(rpcObjects)
        if not layers:
            return

        body = "Which dispatch order to set?"
        if len(layers) > 1:
            title = "Reorder layers"
            for layer in layers:
                body += '\n%s' % layer.data.name
        else:
            title = "Reorder layer %s" % layers[0].data.name

        (order, choice) = QtWidgets.QInputDialog.getInt(self._caller, title, body, 1, 1, 100000, 1)
        if not choice:
            return

        for layer in layers:
            self.cuebotCall(layer.setDispatchOrder, "Reorder Dispatch Failed", order)

        self._update()

    reorder_info = ["Reorder Frames...", None, "configure"]

    def reorder(self, rpcObjects=None):
        layers = self._getOnlyLayerObjects(rpcObjects)
        if not layers:
            return

        # Only allow multiple layers with the same range
        if len({layer.data.range for layer in layers}) != 1:
            return

        __layer = layers[0]
        fs = FileSequence.FrameSet(__layer.data.range)
        fs.normalize()
        __minRange = fs[0]
        __maxRange = fs[-1]

        body = "What frame range should be reordered?"
        if len(layers) > 1:
            title = "Reorder layers"
            for layer in layers:
                body += '\n%s' % layer.data.name
        else:
            title = "Reorder layer %s" % __layer.data.name

        (frameRange, choice) = self.getText(title, body, "%s-%s" % (__minRange, __maxRange))
        if not choice:
            return

        body = "What order should the range %s take?" % frameRange
        items = list(opencue_proto.job_pb2.Order.keys())
        (order, choice) = QtWidgets.QInputDialog.getItem(
            self._caller, title, body, sorted(items), 0, False)
        if not choice:
            return

        for layer in layers:
            self.cuebotCall(layer.reorderFrames, "Reorder Frames Failed",
                            frameRange, getattr(opencue_proto.job_pb2, str(order)))

    stagger_info = ["Stagger Frames...", None, "configure"]

    def stagger(self, rpcObjects=None):
        layers = self._getOnlyLayerObjects(rpcObjects)
        if not layers:
            return

        __layer = layers[0]
        fs = FileSequence.FrameSet(__layer.data.range)
        fs.normalize()
        __minRange = fs[0]
        __maxRange = fs[-1]

        title = "Stagger %s" % __layer.data.name
        body = "What frame range should be staggered?"
        (frameRange, choice) = self.getText(title, body, "%s-%s" % (__minRange, __maxRange))
        if not choice:
            return

        body = "What increment should the range %s be staggered?" % frameRange
        (increment, choice) = QtWidgets.QInputDialog.getInt(
            self._caller, title, body, 1, 1, 100000, 1)
        if not choice:
            return

        self.cuebotCall(__layer.staggerFrames, "Stagger Frames Failed",
                        frameRange, int(increment))


class FrameActions(AbstractActions):
    """Actions for frames."""

    def __init__(self, *args):
        AbstractActions.__init__(self, *args)

    view_info = ["&View Log", None, "log"]

    def view(self, rpcObjects=None):
        frames = self._getOnlyFrameObjects(rpcObjects)
        if frames:
            job = self._getSource()
            if len(frames) <= 6 or \
               cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                      "View %d frame logs?" % len(frames)):
                for frame in frames:
                    cuegui.Utils.popupFrameView(job, frame)

    copyLogPath_info = ["&Copy Log Path", None, "copylogpath"]

    def copyLogPath(self, rpcObjects=None):
        frames = self._getOnlyFrameObjects(rpcObjects)
        if not frames:
            return
        job = self._getSource()
        paths = [cuegui.Utils.getFrameLogFile(job, frame) for frame in frames]
        QtWidgets.QApplication.clipboard().setText("\n".join(paths), QtGui.QClipboard.Clipboard)

    copyFrameName_info = ["&Copy Frame Name", "Copy the frame name to clipboard", "copylogpath"]

    def copyFrameName(self, rpcObjects=None):
        """Copies the selected frame names to the clipboard."""
        frames = self._getOnlyFrameObjects(rpcObjects)
        if frames:
            names = [frame.data.name for frame in frames]
            QtWidgets.QApplication.clipboard().setText(
                " ".join(names), QtGui.QClipboard.Clipboard)

    tail_info = ["&Tail Log", None, "log"]

    def tail(self, rpcObjects=None):
        frames = self._getOnlyFrameObjects(rpcObjects)
        if frames:
            job = self._getSource()
            if len(frames) <= 6 or \
               cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                      "Tail %d frame logs?" % len(frames)):
                for frame in frames:
                    cuegui.Utils.popupFrameTail(job, frame)

    viewLastLog_info = ["View Last Log", None, "loglast"]

    def viewLastLog(self, rpcObjects=None):
        frames = self._getOnlyFrameObjects(rpcObjects)
        if frames:
            job = self._getSource()
            path = cuegui.Utils.getFrameLogFile(job, frames[0])
            files = dict(
                (int(j.split(".")[-1]), j) for j in glob.glob("%s.*" % path) if j[-1].isdigit())
            if files:
                cuegui.Utils.popupView(files[sorted(files.keys())[-1]])
            else:
                cuegui.Utils.popupView(path)

    viewProcesses_info = ["View Processes", None, "viewProcesses"]

    def viewProcesses(self, rpcObjects=None):
        """ Display a Proc's child processes Host statistics."""
        frames = self._getOnlyFrameObjects(rpcObjects)
        hosts = list({frame.data.last_resource.split("/")[0]
                      for frame in frames if frame.data.last_resource})
        if hosts:
            layers = self._getSource().getLayers()
            layer = [l for l in layers if l.data.name == frames[0].data.layer_name]

            if len(layer) > 0:
                job = self._getSource()
                text = "Displaying host stats for each child process for job:\n%s" % job.name()
                title = "View Running Child Proc Host Stats"
                procDialog = cuegui.ProcChildren.ProcChildrenDialog(job=job,
                                                                    layer=layer[0],
                                                                    hosts=hosts,
                                                                    text=text,
                                                                    title=title)
                procDialog.exec_()

    useLocalCores_info = ["Use local cores...",
                          "Set a single frame to use the local desktop cores.",
                          "configure"]

    def useLocalCores(self, rpcObjects=None):
        frames = self._getOnlyFrameObjects(rpcObjects)
        if frames:
            frame = frames[0]
            dialog = cuegui.LocalBooking.LocalBookingDialog(frame, self._caller)
            dialog.exec_()

    xdiff2_info = ["View xdiff of 2 logs", None, "log"]

    def xdiff2(self, rpcObjects=None):
        frames = self._getOnlyFrameObjects(rpcObjects)
        if len(frames) >= 2:
            cuegui.Utils.popupFrameXdiff(self._getSource(), frames[0], frames[1])

    xdiff3_info = ["View xdiff of 3 logs", None, "log"]

    def xdiff3(self, rpcObjects=None):
        frames = self._getOnlyFrameObjects(rpcObjects)
        if len(frames) >= 3:
            cuegui.Utils.popupFrameXdiff(self._getSource(), frames[0], frames[1],  frames[2])

    viewHost_info = ["View Host", None, "log"]

    def viewHost(self, rpcObjects=None):
        frames = self._getOnlyFrameObjects(rpcObjects)
        hosts = list({frame.data.last_resource.split("/")[0]
                      for frame in frames if frame.data.last_resource})
        if hosts:
            self.app.view_hosts.emit(hosts)
            self.app.single_click.emit(opencue.api.findHost(hosts[0]))

    getWhatThisDependsOn_info = ["print getWhatThisDependsOn", None, "log"]

    def getWhatThisDependsOn(self, rpcObjects=None):
        frame = self._getOnlyFrameObjects(rpcObjects)[0]

        for item in frame.getWhatThisDependsOn():
            logger.info(item.data.type, item.data.target, item.data.any_frame, item.data.active)
            logger.info(
                "This: %s %s %s", item.data.depend_er_job, item.data.depend_er_layer,
                item.data.depend_er_frame)
            logger.info(
                "On: %s %s %s", item.data.depend_on_job, item.data.depend_on_layer,
                item.data.depend_on_frame)

    viewDepends_info = ["&View Dependencies...", None, "log"]

    def viewDepends(self, rpcObjects=None):
        frames = self._getOnlyFrameObjects(rpcObjects)
        cuegui.DependDialog.DependDialog(frames[0], self._caller).show()

    getWhatDependsOnThis_info = ["print getWhatDependsOnThis", None, "log"]

    def getWhatDependsOnThis(self, rpcObjects=None):
        frame = self._getOnlyFrameObjects(rpcObjects)[0]
        logger.info(frame.getWhatDependsOnThis())

    retry_info = ["&Retry", None, "retry"]

    def retry(self, rpcObjects=None):
        names = [frame.data.name for frame in self._getOnlyFrameObjects(rpcObjects)]
        if names:
            job = self._getSource()
            # check permissions
            if not cuegui.Utils.isPermissible(job):
                cuegui.Utils.showErrorMessageBox(
                    AbstractActions.USER_INTERACTION_PERMISSIONS.format(
                        "retry frames",
                        job.username())
                )
            else:
                if cuegui.Utils.questionBoxYesNo(
                        self._caller, "Confirm", "Retry selected frames?", names):
                    job.retryFrames(name=names)
                    self._update()

    previewMain_info = ["Preview Main", None, "previewMain"]

    # pylint: disable=broad-except
    def previewMain(self, rpcObjects=None):
        try:
            job = self._getSource()
            frame = self._getOnlyFrameObjects(rpcObjects)[0]
            d = cuegui.PreviewWidget.PreviewProcessorDialog(job, frame, False)
            d.process()
            d.exec_()
        except Exception as e:
            QtWidgets.QMessageBox.critical(None, "Preview Error",
                                           "Error displaying preview frames, %s" % e)

    previewAovs_info = ["Preview All", None, "previewAovs"]

    # pylint: disable=broad-except
    def previewAovs(self, rpcObjects=None):
        try:
            job = self._getSource()
            frame = self._getOnlyFrameObjects(rpcObjects)[0]
            d = cuegui.PreviewWidget.PreviewProcessorDialog(job, frame, True)
            d.process()
            d.exec_()
        except Exception as e:
            QtWidgets.QMessageBox.critical(None, "Preview Error",
                                           "Error displaying preview frames, %s" % e)
    eat_info = ["&Eat", None, "eat"]

    def eat(self, rpcObjects=None):
        names = [frame.data.name for frame in self._getOnlyFrameObjects(rpcObjects)]
        if names:
            if not cuegui.Utils.isPermissible(self._getSource()):
                cuegui.Utils.showErrorMessageBox(
                    AbstractActions.USER_INTERACTION_PERMISSIONS.format(
                        "eat frames",
                        self._getSource().username())
                )
            else:
                if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                                 "Eat selected frames?",
                                                 names):
                    self._getSource().eatFrames(name=names)
                    self._update()

    kill_info = ["&Kill", None, "kill"]

    def kill(self, rpcObjects=None):
        names = [frame.data.name for frame in self._getOnlyFrameObjects(rpcObjects)]
        if names:
            if not cuegui.Utils.isPermissible(self._getSource()):
                cuegui.Utils.showErrorMessageBox(
                    AbstractActions.USER_INTERACTION_PERMISSIONS.format(
                        "kill frames",
                        self._getSource().username()))
            else:
                if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                                 "Kill selected frames?",
                                                 names):
                    self._getSource().killFrames(reason=DEFAULT_FRAME_KILL_REASON,
                                                 name=names)
                    self._update()

    markAsWaiting_info = ["Mark as &waiting", None, "configure"]

    def markAsWaiting(self, rpcObjects=None):
        names = [frame.data.name for frame in self._getOnlyFrameObjects(rpcObjects)]
        if names:
            if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                             "Mark selected frames as waiting?\n"
                                             "(Ignores all of the frames's dependencies once)",
                                             names):
                self._getSource().markAsWaiting(name=names)
                self._update()

    dropDepends_info = ["D&rop depends", None, "configure"]

    def dropDepends(self, rpcObjects=None):
        frames = self._getOnlyFrameObjects(rpcObjects)
        names = [frame.data.name for frame in frames]
        if frames:
            if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                             "Drop dependencies on selected frames?\n"
                                             "(Drops all of the frame's dependencies)",
                                             names):
                # Remove all dependency types
                #  - get what frame depends on and remove each one
                for frame in frames:
                    dependencies = frame.getWhatThisDependsOn()
                    for d in dependencies:
                        d.satisfy()
                self._update()

    dependWizard_info = ["Dependency &Wizard...", None, "configure"]

    def dependWizard(self, rpcObjects=None):
        frames = self._getOnlyFrameObjects(rpcObjects)
        if frames:
            cuegui.DependWizard.DependWizard(self._caller, [self._getSource()], frames=frames)

    markdone_info = ["Mark done", None, "markdone"]

    def markdone(self, rpcObjects=None):
        frames = self._getOnlyFrameObjects(rpcObjects)
        if frames:
            frameNames = [frame.data.name for frame in frames]
            if cuegui.Utils.questionBoxYesNo(
                    self._caller, "Confirm",
                    'Mark done all selected frames?\n'
                    '(Drops any dependencies that are waiting on these frames)', frameNames):
                self._getSource().markdoneFrames(name=frameNames)
                self._update()

    reorder_info = ["Reorder...", None, "configure"]

    def reorder(self, rpcObjects=None):
        frames = self._getOnlyFrameObjects(rpcObjects)
        if not frames:
            return

        __job = self._getSource()

        title = "Reorder %s" % __job.data.name
        body = "How should these frames be reordered?"
        items = list(opencue_proto.job_pb2.Order.keys())
        (order, choice) = QtWidgets.QInputDialog.getItem(
            self._caller, title, body, sorted(items), 0, False)
        if not choice:
            return

        # Store the proxy and a place for the frame numbers keyed to the layer name
        __layersDict = {layer.data.name: (layer, []) for layer in __job.getLayers()}

        # For each frame, store the number in the list for that layer
        for frame in frames:
            __layersDict[frame.data.layer_name][1].append(str(frame.data.number))

        # For each layer, join the frame range and reorder the frames
        for layer in __layersDict:
            (layerProxy, frames) = __layersDict[layer]
            if frames:
                fs = FileSequence.FrameSet(",".join(frames))
                fs.normalize()
                self.cuebotCall(layerProxy.reorderFrames,
                                "Reorder Frames Failed",
                                str(fs),
                                getattr(opencue_proto.job_pb2, str(order)))

    copyLogFileName_info = ["Copy log file name", None, "configure"]

    def copyLogFileName(self, rpcObjects=None):
        frames = self._getOnlyFrameObjects(rpcObjects)
        if not frames:
            return
        job = self._getSource()
        paths = [cuegui.Utils.getFrameLogFile(job, frame) for frame in frames]
        QtWidgets.QApplication.clipboard().setText(paths,
                                                   QtGui.QClipboard.Clipboard)

    eatandmarkdone_info = ["Eat and Mark done", None, "eatandmarkdone"]

    def eatandmarkdone(self, rpcObjects=None):
        frames = self._getOnlyFrameObjects(rpcObjects)
        if frames:
            frameNames = [frame.data.name for frame in frames]
            #check permissions
            if not cuegui.Utils.isPermissible(self._getSource()):
                cuegui.Utils.showErrorMessageBox(
                    AbstractActions.USER_INTERACTION_PERMISSIONS.format(
                        "eat and mark done frames",
                        self._getSource().username())
                )
                return
            if not cuegui.Utils.questionBoxYesNo(
                    self._caller, "Confirm",
                    "Eat and Mark done all selected frames?\n"
                    "(Drops any dependencies that are waiting on these frames)\n\n"
                    "If a frame is part of a layer that will now only contain\n"
                    "eaten or succeeded frames, any dependencies on the\n"
                    "layer will be dropped as well.",
                    frameNames):
                return

            # Mark done the layers to drop their dependencies if the layer is done

            if len(frames) == 1:
                # Since only a single frame selected, check if layer is only one frame
                layer = opencue.api.findLayer(self._getSource().data.name,
                                                frames[0].data.layer_name)
                if layer.data.layer_stats.total_frames == 1:
                    # Single frame selected of single frame layer, mark done and eat it all
                    layer.eat()
                    layer.markdone()

                    self._update()
                    return

            self._getSource().eatFrames(name=frameNames)
            self._getSource().markdoneFrames(name=frameNames)

            # Warning: The below assumes that eaten frames are desired to be markdone

            # Wait for the markDoneFrames to be processed, then drop the dependencies on
            # the layer if all frames are done.
            layerNames = [frame.data.layer_name for frame in frames]
            time.sleep(1)
            for layer in self._getSource().getLayers():
                if layer.data.name in layerNames:
                    if (
                            layer.data.layer_stats.eaten_frames +
                            layer.data.layer_stats.succeeded_frames ==
                            layer.data.layer_stats.total_frames):
                        layer.markdone()
            self._update()


class ShowActions(AbstractActions):
    """Actions for shows."""

    def __init__(self, *args):
        AbstractActions.__init__(self, *args)

    properties_info = ["Show Properties", None, "view"]
    def properties(self, rpcObjects=None):
        shows = self._getOnlyShowObjects(rpcObjects)
        for show in shows:
            cuegui.ShowDialog.ShowDialog(show, self._caller).show()

    createSubscription_info = ["Create Subscription...", None, "configure"]
    def createSubscription(self, rpcObjects=None):
        d = cuegui.CreatorDialog.SubscriptionCreatorDialog(
            show=self._getOnlyShowObjects(rpcObjects)[0])
        d.exec_()

    viewTasks_info = ["View Tasks...", None, "view"]
    def viewTasks(self, rpcObjects=None):
        shows = self._getOnlyShowObjects(rpcObjects)
        for show in shows:
            cuegui.TasksDialog.TasksDialog(show, self._caller).show()


class RootGroupActions(AbstractActions):
    """"Actions for root groups."""

    def __init__(self, *args):
        AbstractActions.__init__(self, *args)

    properties_info  = ["Show Properties...", None, "view"]
    def properties(self, rpcObjects=None):
        rootgroups = self._getOnlyRootGroupObjects(rpcObjects)
        if rootgroups:
            cuegui.ShowDialog.ShowDialog(
                opencue.api.findShow(rootgroups[0].data.name), self._caller).show()

    groupProperties_info  = ["Group Properties...", None, "view"]
    def groupProperties(self, rpcObjects=None):
        rootgroups = self._getOnlyRootGroupObjects(rpcObjects)
        for rootgroup in rootgroups:
            cuegui.GroupDialog.ModifyGroupDialog(rootgroup, self._caller).show()
        self._update()

    setCuewho_info = ["Change Cuewho...", None, "configure"]
    def setCuewho(self, rpcObjects=None):
        rootgroups = self._getOnlyRootGroupObjects(rpcObjects)
        if rootgroups:
            names = [rootgroup.data.name for rootgroup in rootgroups]
            title = "Set Cuewho"
            body = "Who should be cuewho on the following shows?\n%s" % "\n".join(names)
            (name, choice) = self.getText(title, body, cuegui.Utils.getUsername())
            if choice:
                for rootgroup in rootgroups:
                    logger.info(subprocess.check_output(
                        "cuewho -s %s -who %s" % (rootgroup.data.name, name)))

    showCuewho_info = ["Display Cuewho", None, "configure"]
    def showCuewho(self, rpcObjects=None):
        rootgroups = self._getOnlyRootGroupObjects(rpcObjects)
        if rootgroups:
            message = []
            for rootgroup in rootgroups:
                cuewho = cuegui.Utils.getCuewho(rootgroup.data.name)
                extension = cuegui.Utils.getExtension(cuewho)
                message.append("Cuewho for %s is: %s %s" % (rootgroup.data.name, cuewho, extension))
            QtWidgets.QMessageBox.information(
                self._caller, "Show Cuewho", '\n'.join(message), QtWidgets.QMessageBox.Ok)

    createGroup_info = ["Create Group...", None, "configure"]
    def createGroup(self, rpcObjects=None):
        rootgroups = self._getOnlyRootGroupObjects(rpcObjects)
        if len(rootgroups) == 1:
            cuegui.GroupDialog.NewGroupDialog(rootgroups[0], self._caller).show()
            self._update()

    viewFilters_info = ["View Filters...", None, "view"]
    def viewFilters(self, rpcObjects=None):
        for rootgroup in self._getOnlyRootGroupObjects(rpcObjects):
            cuegui.FilterDialog.FilterDialog(
                opencue.api.findShow(rootgroup.data.name), self._caller).show()

    taskProperties_info = ["Task Properties...", None, "view"]
    def taskProperties(self, rpcObjects=None):
        for rootgroup in self._getOnlyRootGroupObjects(rpcObjects):
            cuegui.TasksDialog.TasksDialog(
                opencue.api.findShow(rootgroup.data.name), self._caller).show()


    serviceProperties_info = ["Service Properties...", None, "view"]
    def serviceProperties(self, rpcObjects=None):
        for rootgroup in self._getOnlyRootGroupObjects(rpcObjects):
            cuegui.ServiceDialog.ServiceDialog(
                opencue.api.findShow(rootgroup.data.name), self._caller).exec_()


class GroupActions(AbstractActions):
    """Actions for groups."""

    def __init__(self, *args):
        AbstractActions.__init__(self, *args)

    properties_info = ["Group Properties", None, "view"]
    def properties(self, rpcObjects=None):
        groups = self._getOnlyGroupObjects(rpcObjects)
        for group in groups:
            cuegui.GroupDialog.ModifyGroupDialog(group, self._caller).show()
        self._update()

    createGroup_info = ["Create Group...", None, "configure"]
    def createGroup(self, rpcObjects=None):
        groups = self._getOnlyGroupObjects(rpcObjects)
        if len(groups) == 1:
            cuegui.GroupDialog.NewGroupDialog(groups[0], self._caller).show()
            self._update()

    deleteGroup_info = ["Delete Group", None, "configure"]
    def deleteGroup(self, rpcObjects=None):
        groups = self._getOnlyGroupObjects(rpcObjects)
        if groups:
            if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                             "Delete selected groups?",
                                             [group.name() for group in groups]):
                groups = [group.asGroup()
                          if isinstance(group, opencue.wrappers.group.NestedGroup) else group
                          for group in groups]
                self._runAction("Delete groups", groups, lambda group: group.delete())


class SubscriptionActions(AbstractActions):
    """Actions for subscriptions."""

    def __init__(self, *args):
        AbstractActions.__init__(self, *args)

    editSize_info = ["Edit Subscription Size...", None, "configure"]
    def editSize(self, rpcObjects=None):
        subs = self._getSelected(rpcObjects)
        if subs:
            current = max([sub.data.size for sub in subs])
            title = "Edit Subscription Size"
            body = "Please enter the new subscription size value:\nThis " \
                   "should only be changed by administrators.\nPlease " \
                   "contact the resource department."
            minSize = 0
            decimalPlaces = 0
            (value, choice) = QtWidgets.QInputDialog.getDouble(
                self._caller, title, body, current/100.0, minSize, cuegui.Constants.QT_MAX_INT,
                decimalPlaces)
            if choice:
                msg = QtWidgets.QMessageBox()
                msg.setText(
                    "You are about to modify a number that can affect a show's billing. Are you "
                    "sure you want to do this?")
                msg.setStandardButtons(QtWidgets.QMessageBox.Yes | QtWidgets.QMessageBox.No)
                msg.setDefaultButton(QtWidgets.QMessageBox.No)
                if msg.exec_() == QtWidgets.QMessageBox.No:
                    return

                self._runAction("Set subscription size", subs,
                                lambda sub: sub.setSize(int(value*100.0)))

    editBurst_info = ["Edit Subscription Burst...", None, "configure"]
    def editBurst(self, rpcObjects=None):
        subs = self._getSelected(rpcObjects)
        if subs:
            current = max([sub.data.burst for sub in subs])
            title = "Edit Subscription Burst"
            body = "Please enter the maximum number of cores that this " \
                   "subscription should be allowed to reach:"
            minSize = 0
            decimalPlaces = 0
            (value, choice) = QtWidgets.QInputDialog.getDouble(
                self._caller, title, body, current/100.0, minSize, cuegui.Constants.QT_MAX_INT,
                decimalPlaces)
            if choice:
                self._runAction("Set subscription burst", subs,
                                lambda sub: sub.setBurst(int(value*100.0)))

    def canEditMaxSlots(self, rpcObjects=None):
        """Returns True unless a selected subscription comes from a Cuebot that
        predates slot-based booking, which has no call to set the limit."""
        subs = self._getSelected(rpcObjects)
        return all(sub.data.HasField("max_slots") for sub in subs)

    editMaxSlots_info = ["Edit Subscription Max Slots...", None, "configure"]
    def editMaxSlots(self, rpcObjects=None):
        subs = self._getSelected(rpcObjects)
        if subs:
            current = max([cuegui.Utils.getSlotLimit(sub.data, "max_slots") for sub in subs])
            title = "Edit Subscription Max Slots"
            body = "Please enter the maximum number of slots that this " \
                   "subscription's slot-based layers should be allowed to reserve:\n" \
                   "-1 = unlimited, 0 = reject all slot work"
            (value, choice) = QtWidgets.QInputDialog.getInt(
                self._caller, title, body, current, -1, cuegui.Constants.QT_MAX_INT, 1)
            if choice:
                self._runAction("Set subscription max slots", subs,
                                lambda sub: sub.setMaxSlots(int(value)))

    delete_info = ["Delete Subscription", None, "configure"]
    def delete(self, rpcObjects=None):
        subs = self._getSelected(rpcObjects)
        if subs:
            if cuegui.Utils.questionBoxYesNo(self._caller, "Delete Subscriptions?",
                                             "Are you sure you want to delete these subscriptions?",
                                             [sub.data.name for sub in subs]):
                self._runAction("Delete subscriptions", subs, lambda sub: sub.delete())


class AllocationActions(AbstractActions):
    """Actions for allocations."""

    def __init__(self, *args):
        AbstractActions.__init__(self, *args)


class HostActions(AbstractActions):
    """Actions for hosts."""

    def __init__(self, *args):
        AbstractActions.__init__(self, *args)

    def canTakeOwnership(self, rpcObjects=None):
        """Returns True when the selected host can be taken over."""
        hosts = self._getOnlyHostObjects(rpcObjects)
        return len(hosts) == 1 and hosts[0].data.lock_state == opencue.api.host_pb2.NIMBY_LOCKED

    takeOwnership_info = ["Take Ownership", "Take ownership of a NIMBY-locked host", "configure"]

    def takeOwnership(self, rpcObjects=None):
        hosts = self._getOnlyHostObjects(rpcObjects)
        if len(hosts) != 1:
            return

        host = hosts[0]
        if host.data.lock_state != opencue.api.host_pb2.NIMBY_LOCKED:
            return

        default_user = getpass.getuser()
        title = "Take Ownership"
        body = "Which username should own %s?" % host.data.name
        (user_name, choice) = QtWidgets.QInputDialog.getText(
            self._caller, title, body, QtWidgets.QLineEdit.Normal, default_user)
        if not choice:
            return

        user_name = str(user_name).strip()
        if not user_name:
            return

        owner = None
        create_owner = False
        try:
            owner = opencue.api.getOwner(user_name)
        except opencue.EntityNotFoundException:
            create_owner = True
        except opencue.exception.CueException as e:
            cuegui.Utils.showErrorMessageBox(str(e))
            return

        current_owner = None
        host_has_owner = True
        try:
            current_owner = host.getDeed().getOwner().name()
        except opencue.EntityNotFoundException:
            host_has_owner = False
        except opencue.exception.CueException:
            logger.exception("Failed to resolve current owner for host %s", host.data.name)

        if not host_has_owner:
            confirm_message = None
        elif current_owner is None:
            confirm_message = "Host %s ownership could not be determined. Take ownership?" % (
                host.data.name)
        elif current_owner != user_name:
            confirm_message = "Host %s is currently owned by %s. Take ownership?" % (
                host.data.name, current_owner)
        else:
            confirm_message = None

        if confirm_message and not cuegui.Utils.questionBoxYesNo(
                self._caller,
                "Confirm",
                confirm_message):
            return

        if create_owner:
            try:
                show_name = os.environ.get("SHOW", "pipe")
                owner = opencue.api.findShow(show_name).createOwner(user_name)
            except opencue.exception.CueException as e:
                cuegui.Utils.showErrorMessageBox(str(e))
                return

        try:
            owner.takeOwnership(host.data.name)
        except opencue.exception.CueException as e:
            cuegui.Utils.showErrorMessageBox(str(e))
            return
        self._update()

    viewComments_info = ["Comments...", None, "comment"]

    def viewComments(self, rpcObjects=None):
        hosts = self._getOnlyHostObjects(rpcObjects)
        if hosts:
            cuegui.Comments.CommentListDialog(hosts, self._caller).show()

    viewProc_info = ["View Procs", None, "log"]

    def viewProc(self, rpcObjects=None):
        hosts = self._getOnlyHostObjects(rpcObjects)
        hosts = list({host.data.name for host in hosts})
        if hosts:
            self.app.view_procs.emit(hosts)

    def canSetConcurrentSlotsLimit(self, rpcObjects=None):
        """Returns True unless a selected host comes from a Cuebot that predates
        slot-based booking, which has no call to set the limit."""
        hosts = self._getOnlyHostObjects(rpcObjects)
        return all(host.data.HasField("concurrent_slots_limit") for host in hosts)

    setConcurrentSlotsLimit_info = ["Update Slot Limit...", None, "configure"]

    def setConcurrentSlotsLimit(self, rpcObjects=None):
        """Set the concurrent slots limit for selected hosts."""
        hosts = self._getOnlyHostObjects(rpcObjects)
        if not hosts:
            return

        # Current value from the first selected host.
        current = (cuegui.Utils.getSlotLimit(hosts[0].data, "concurrent_slots_limit")
                   if len(hosts) == 1 else -1)

        title = "Set Concurrent Slots Limit"
        body = "Enter the maximum concurrent slots for this host.\n" \
               "When >= 0 the host becomes slot-based: it only runs layers with a " \
               "slots_required field (regular cores/memory/gpu booking is disabled).\n\n" \
               "-1 = regular host (disable slot mode)\n" \
               " 0 = slot host, but reject all slot work\n" \
               " N = allow up to N concurrent slots"

        (value, choice) = QtWidgets.QInputDialog.getInt(
            self._caller,
            title,
            body,
            current,  # current value
            -1,  # minimum value (-1 disables slot mode)
            10000,  # maximum value
            1,  # step
        )

        if choice:
            busy = self._hostsRunningFramesOnSlotModeChange(hosts, int(value))
            # A failed lookup leaves it unknown whether a host runs frames, so change none.
            if busy is None:
                return
            if busy and not cuegui.Utils.questionBoxYesNo(
                    self._caller,
                    "Hosts Are Running Frames",
                    "These hosts are running frames. Switching a host between slot-based "
                    "and regular booking doesn't stop its frames, and the new kind of work "
                    "is booked without counting them, which can overload the host.\n\n"
                    "To avoid this, lock the hosts, wait for their frames to finish, "
                    "change the limit, then unlock them.\n\n"
                    "Change the limit anyway?",
                    busy):
                return
            for host in hosts:
                self.cuebotCall(
                    host.setConcurrentSlotsLimit,
                    "Set Concurrent Slots Limit on %s Failed" % host.data.name,
                    int(value),
                )
            self._update()

    def _hostsRunningFramesOnSlotModeChange(self, hosts, limit):
        """Returns the hosts that a new concurrent slots limit switches between slot-based
        and regular booking while they run frames, each as its name and frame count.
        A slot frame reserves no cores, so only the host's procs show what it runs.
        Returns None if looking up a host's procs fails."""
        busy = []
        for host in hosts:
            isSlotHost = cuegui.Utils.getSlotLimit(host.data, "concurrent_slots_limit") >= 0
            if isSlotHost == (limit >= 0):
                continue
            procs = self.cuebotCall(
                host.getProcs, "Get Running Frames on %s Failed" % host.data.name)
            # cuebotCall returns None on failure; an empty list means no running frames.
            if procs is None:
                return None
            if procs:
                busy.append("%s (%d running frames)" % (host.data.name, len(procs)))
        return busy

    lock_info = ["Lock Host", None, "lock"]

    def lock(self, rpcObjects=None):
        hosts = self._getOnlyHostObjects(rpcObjects)
        for host in hosts:
            host.lock()
        self._update()

    unlock_info = ["Unlock Host", None, "lock"]

    def unlock(self, rpcObjects=None):
        hosts = self._getOnlyHostObjects(rpcObjects)
        for host in hosts:
            host.unlock()
        self._update()

    delete_info = ["Delete Host", "Delete host from cuebot", "kill"]

    def delete(self, rpcObjects=None):
        hosts = self._getOnlyHostObjects(rpcObjects)
        title = "Confirm"
        body = "Delete selected hosts?\n\nThis should only be done\nby opencue administrators!"
        if cuegui.Utils.questionBoxYesNo(self._caller,
                                         title,
                                         body,
                                         [host.data.name for host in hosts]):
            for host in hosts:
                for rp in host.getRenderPartitions():
                    rp.delete()

                self.cuebotCall(host.delete,
                                "Delete %s Failed" % host.data.name)
            self._update()

    rebootWhenIdle_info = ["Reboot when idle", None, "retry"]

    def rebootWhenIdle(self, rpcObjects=None):
        hosts = self._getOnlyHostObjects(rpcObjects)
        title = "Confirm"
        body = ("Send request to lock the machine and reboot it when idle?\n\n" +
                "This should only be done\n" +
                "by opencue administrators!")
        if cuegui.Utils.questionBoxYesNo(self._caller,
                                         title,
                                         body,
                                         [host.data.name for host in hosts]):
            for host in hosts:
                self.cuebotCall(host.rebootWhenIdle,
                                "Reboot %s When Idle Failed" % host.data.name)
            self._update()

    restartServiceWhenIdle_info = ["Restart service when idle", None, "retry"]

    def restartServiceWhenIdle(self, rpcObjects=None):
        hosts = self._getOnlyHostObjects(rpcObjects)
        title = "Confirm"
        body = ("Send request to restart the RQD service when the host becomes idle?\n\n" +
                "The host stops booking new frames (shown as REBOOT_WHEN_IDLE)\n" +
                "and returns to UP once the service has restarted.\n" +
                "The machine will NOT be rebooted.\n\n" +
                "Requires a host in the UP state running the Rust RQD.")
        if cuegui.Utils.questionBoxYesNo(self._caller,
                                         title,
                                         body,
                                         [host.data.name for host in hosts]):
            for host in hosts:
                self.cuebotCall(host.restartRqdWhenIdle,
                                "Restart service on %s When Idle Failed" % host.data.name)
            self._update()

    restartServiceNow_info = ["Restart service now", None, "retry"]

    def restartServiceNow(self, rpcObjects=None):
        hosts = self._getOnlyHostObjects(rpcObjects)
        title = "Confirm"
        body = ("Restart the RQD service now?\n\n" +
                "Running frames are not killed and will be recovered by the\n" +
                "restarted service. The host stops booking during the short\n" +
                "restart window (shown as REBOOTING) and returns to UP after.\n" +
                "The machine will NOT be rebooted.\n\n" +
                "Requires a host in the UP state running the Rust RQD.")
        if cuegui.Utils.questionBoxYesNo(self._caller,
                                         title,
                                         body,
                                         [host.data.name for host in hosts]):
            for host in hosts:
                self.cuebotCall(host.restartRqdNow,
                                "Restart service on %s Failed" % host.data.name)
            self._update()

    addTags_info = ["Add Tags...", None, "configure"]

    def addTags(self, rpcObjects=None):
        hosts = self._getOnlyHostObjects(rpcObjects)
        if hosts:
            title = "Add Tags"
            body = "What tags should be added?\n\nUse a comma or space between each"
            (tags, choice) = self.getText(title, body, "")
            if choice:
                tags = str(tags).replace(" ", ",").split(",")
                for host in hosts:
                    self.cuebotCall(host.addTags,
                                    "Add Tags to %s Failed" % host.data.name,
                                    tags)
                self._update()

    removeTags_info = ["Remove Tags...", None, "configure"]

    def removeTags(self, rpcObjects=None):
        hosts = self._getOnlyHostObjects(rpcObjects)
        if hosts:
            title = "Remove Tags"
            body = "What tags should be removed?\n\nUse a comma or space between each"
            (tags, choice) = self.getText(title, body, ",".join(hosts[0].data.tags))
            if choice:
                tags = str(tags).replace(" ", ",").split(",")
                for host in hosts:
                    self.cuebotCall(host.removeTags,
                                    "Remove Tags From %s Failed" % host.data.name,
                                    tags)
                self._update()

    renameTag_info = ["Rename Tag...", None, "configure"]

    def renameTag(self, rpcObjects=None):
        hosts = self._getOnlyHostObjects(rpcObjects)
        if hosts:
            title = "Rename tag"
            body = "What tag should be renamed?"
            (oldTag, choice) = QtWidgets.QInputDialog.getItem(
                self._caller, title, body, hosts[0].data.tags, 0, False)
            if not choice:
                return

            oldTag = str(oldTag)
            title = "Rename tag"
            body = "What is the new name for the tag?"
            (newTag, choice) = self.getText(title, body, oldTag)
            if not choice:
                return

            for host in hosts:
                self.cuebotCall(
                    host.renameTag, "Rename Tags on %s Failed" % host.data.name, oldTag, newTag)
            self._update()

    changeAllocation_info = ["Change Allocation...", None, "configure"]

    def changeAllocation(self, rpcObjects=None):
        hosts = self._getOnlyHostObjects(rpcObjects)
        if hosts:
            allocations = {alloc.data.name: alloc for alloc in opencue.api.getAllocations()}
            title = "Move host to allocation"
            body = "What allocation should the host(s) be moved to?"
            (allocationName, choice) = QtWidgets.QInputDialog.getItem(
                self._caller, title, body, sorted(allocations.keys()), 0, False)
            if choice:
                allocation = allocations[str(allocationName)]
                error_hosts = []
                for host in hosts:
                    # pylint: disable=broad-except
                    try:
                        self.cuebotCall(host.setAllocation,
                            "Set Allocation on %s Failed" % host.data.name,
                            allocation)
                    except Exception as e:
                        # Handle allocation modification errors separately
                        # pylint: disable=no-member
                        if (hasattr(e, "details") and
                            "EntityModificationError" in str(e.details())):
                            error_hosts.append(host.name())
                        else:
                            raise
                if error_hosts:
                    error_msg = "{hosts} not moved.\nHosts with reserved cores " \
                                "cannot be moved between allocations."
                    QtWidgets.QMessageBox.warning(self._caller,
                                "Warning",
                                error_msg.format(hosts=", ".join(error_hosts)),
                                QtWidgets.QMessageBox.Ok)
                self._update()

    setRepair_info = ["Set Repair State", None, "configure"]

    def setRepair(self, rpcObjects=None):
        hosts = self._getOnlyHostObjects(rpcObjects)
        repair = opencue.api.host_pb2.REPAIR
        for host in hosts:
            if host.data.state != repair:
                host.setHardwareState(repair)
        self._update()

    clearRepair_info = ["Clear Repair State", None, "configure"]

    def clearRepair(self, rpcObjects=None):
        hosts = self._getOnlyHostObjects(rpcObjects)
        repair = opencue.api.host_pb2.REPAIR
        down = opencue.api.host_pb2.DOWN
        for host in hosts:
            if host.data.state == repair:
                host.setHardwareState(down)
        self._update()

    setThreadModeAuto_info = ["Thread Mode Auto", None, "configure"]
    def setThreadModeAuto(self, rpcObjects=None):
        for host in self._getOnlyHostObjects(rpcObjects):
            host.setThreadMode("AUTO")
        self._update()

    setThreadModeAll_info = ["Thread Mode All", None, "configure"]
    def setThreadModeAll(self, rpcObjects=None):
        for host in self._getOnlyHostObjects(rpcObjects):
            host.setThreadMode("ALL")
        self._update()

    setThreadModeVariable_info = ["Thread Mode Variable", None, "configure"]
    def setThreadModeVariable(self, rpcObjects=None):
        for host in self._getOnlyHostObjects(rpcObjects):
            host.setThreadMode("VARIABLE")
        self._update()


class ProcActions(AbstractActions):
    """Actions for procs."""

    def __init__(self, *args):
        AbstractActions.__init__(self, *args)

    view_info = ["&View Job", None, "view"]

    def view(self, rpcObjects=None):
        for job in list({proc.data.job_name for proc in self._getOnlyProcObjects(rpcObjects)}):
            try:
                self.app.view_object.emit(opencue.api.findJob(job))
            except opencue.exception.CueException:
                logger.warning("Unable to load: %s", job)

    kill_info = ["&Kill", None, "kill"]

    def kill(self, rpcObjects=None):
        procs = self._getOnlyProcObjects(rpcObjects)
        if procs:
            if not cuegui.Utils.isPermissible(self._getSource()):
                cuegui.Utils.showErrorMessageBox(
                    AbstractActions.USER_INTERACTION_PERMISSIONS.format(
                        "eat and mark done frames",
                        self._getSource().username())
                )
            else:
                if cuegui.Utils.questionBoxYesNo(
                        self._caller, "Confirm", "Kill selected frames?",
                        ["%s -> %s @ %s" % (
                            proc.data.job_name,
                            proc.data.frame_name,
                            proc.data.name)
                         for proc in procs]):
                    for proc in procs:
                        self.cuebotCall(proc.kill,
                                        "Kill Proc %s Failed" % proc.data.name)
                    self._update()

    unbook_info = ["Unbook", None, "eject"]

    def unbook(self, rpcObjects=None):
        procs = self._getOnlyProcObjects(rpcObjects)
        if procs:
            if cuegui.Utils.questionBoxYesNo(
                    self._caller, "Confirm", "Unbook selected frames?",
                    ["%s -> %s @ %s" % (proc.data.job_name, proc.data.frame_name, proc.data.name)
                     for proc in procs]):
                for proc in procs:
                    self.cuebotCall(proc.unbook,
                                    "Unbook Proc %s Failed" % proc.data.name,
                                    False)
                self._update()

    unbookKill_info = ["Unbook and Kill", None, "unbookkill"]

    def unbookKill(self, rpcObjects=None):
        procs = self._getOnlyProcObjects(rpcObjects)
        if procs:
            if cuegui.Utils.questionBoxYesNo(
                    self._caller, "Confirm", "Unbook and Kill selected frames?",
                    ["%s -> %s @ %s" % (proc.data.job_name, proc.data.frame_name, proc.data.name)
                     for proc in procs]):
                for proc in procs:
                    self.cuebotCall(proc.unbook,
                                    "Unbook and Kill Proc %s Failed" % proc.data.name,
                                    True)
                self._update()


class DependenciesActions(AbstractActions):
    """Actions for depends."""

    def __init__(self, *args):
        AbstractActions.__init__(self, *args)

    satisfy_info = ["Satisfy Dependency", None, "kill"]

    def satisfy(self, rpcObjects=None):
        dependencies = self._getSelected(rpcObjects)
        for dependency in dependencies:
            dependency.satisfy()
        self._update()

    unsatisfy_info = ["Unsatisfy Dependency", None, "retry"]

    def unsatisfy(self, rpcObjects=None):
        dependencies = self._getSelected(rpcObjects)
        for dependency in dependencies:
            dependency.unsatisfy()
        self._update()


class FilterActions(AbstractActions):
    """Actions for filters."""

    def __init__(self, *args):
        AbstractActions.__init__(self, *args)

    rename_info = ["Rename...", None, ""]

    def rename(self, rpcObjects=None):
        filters = self._getSelected(rpcObjects)
        if filters:
            title = "Rename Filter"
            body = "What is the new name for the filter?"
            (name, choice) = self.getText(title, body, filters[0].data.name)

            if choice:
                filters[0].setName(name)
                self._update()

    delete_info = ["Delete", None, "kill"]

    def delete(self, rpcObjects=None):
        filters = self._getSelected(rpcObjects)
        if filters:
            if cuegui.Utils.questionBoxYesNo(
                    self._caller, "Confirm", "Delete selected filters?",
                    [selectedFilter.data.name for selectedFilter in filters]):
                for filterToDelete in filters:
                    filterToDelete.delete()
                self._update()

    raiseOrder_info = ["Raise Order", None, ""]

    def raiseOrder(self, rpcObjects=None):
        filters = self._getSelected(rpcObjects)
        for selectedFilter in filters:
            selectedFilter.raiseOrder()
        self._update()

    lowerOrder_info = ["Lower Order", None, ""]

    def lowerOrder(self, rpcObjects=None):
        filters = self._getSelected(rpcObjects)
        for selectedFilter in filters:
            selectedFilter.lowerOrder()
        self._update()

    orderFirst_info = ["Order First", None, ""]

    def orderFirst(self, rpcObjects=None):
        filters = self._getSelected(rpcObjects)
        for selectedFilter in filters:
            selectedFilter.orderFirst()
        self._update()

    orderLast_info = ["Order Last", None, ""]

    def orderLast(self, rpcObjects=None):
        filters = self._getSelected(rpcObjects)
        for selectedFilter in filters:
            selectedFilter.orderLast()
        self._update()

    setOrder_info = ["Set Order...", None, ""]

    def setOrder(self, rpcObjects=None):
        filters = self._getSelected(rpcObjects)
        if filters:
            title = "Set Filter Order"
            body = "Please enter the new filter order:"
            (value, choice) = QtWidgets.QInputDialog.getInt(self._caller,
                                                            title, body,
                                                            filters[0].order(),
                                                            0, 50000, 1)
            if choice:
                filters[0].setOrder(int(value))
                self._update()


class MatcherActions(AbstractActions):
    """Actions for matchers."""

    def __init__(self, *args):
        AbstractActions.__init__(self, *args)

    delete_info = ["Delete", None, "kill"]
    def delete(self, rpcObjects=None):
        matchers = self._getSelected(rpcObjects)
        if matchers:
            if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                             "Delete selected matchers?",
                                             [matcher.name() for matcher in matchers]):
                for matcher in matchers:
                    matcher.delete()
                self._update()

    setValue_info = ["Change Value...", None, "configure"]
    def setValue(self, rpcObjects=None):
        matchers = self._getSelected(rpcObjects)
        if matchers:
            title = "Change Matcher Value"
            body = "What is the new value for the matcher?"
            (value, choice) = self.getText(title, body, matchers[0].input())

            if choice:
                matchers[0].setValue(value)
                self._update()


class ActionActions(AbstractActions):
    """Actions for filter actions."""

    def __init__(self, *args):
        AbstractActions.__init__(self, *args)

    delete_info = ["Delete", None, "kill"]
    def delete(self, rpcObjects=None):
        actions = self._getSelected(rpcObjects)
        if actions:
            if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                             "Delete selected actions?",
                                             [action.name() for action in actions]):
                for action in actions:
                    action.delete()
                self._update()


class TaskActions(AbstractActions):
    """Actions for tasks."""

    def __init__(self, *args):
        AbstractActions.__init__(self, *args)

    setMinCores_info = ["Set Minimum Cores...", "Set Task(s) Minimum Cores", "configure"]
    def setMinCores(self, rpcObjects=None):
        tasks = self._getSelected(rpcObjects)
        if tasks:
            current = max([task.data.min_cores for task in tasks])
            title = "Set Minimum Cores"
            body = "Please enter the new minimum cores value:"
            (value, choice) = QtWidgets.QInputDialog.getDouble(self._caller,
                                                               title, body,
                                                               current,
                                                               0, 50000, 0)
            if choice:
                for task in tasks:
                    task.setMinCores(float(value))
                self._update()

    clearAdjustment_info = [
        "Clear Minimum Core Adjustment", "Clear Task(s) Minimum Core Adjustment", "configure"]
    def clearAdjustment(self, rpcObjects=None):
        tasks = self._getSelected(rpcObjects)
        for task in tasks:
            task.clearAdjustments()
        self._update()

    delete_info = ["Delete Task", None, "configure"]
    def delete(self, rpcObjects=None):
        tasks = self._getOnlyTaskObjects(rpcObjects)
        if tasks:
            if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                             "Delete selected tasks?",
                                             [task.data.shot for task in tasks]):
                for task in tasks:
                    task.delete()
                self._update()


class LimitActions(AbstractActions):
    """Actions for limits."""

    def __init__(self, *args):
        AbstractActions.__init__(self, *args)

    create_info = ["Create Limit", None, "configure"]
    def create(self, rpcObjects=None):
        dialog = cuegui.LimitDialogs.CreateLimitDialog(self._caller)
        if dialog.exec_():
            self._update()

    delete_info = ["Delete Limit", None, "kill"]
    def delete(self, rpcObjects=None):
        limits = self._getSelected(rpcObjects)
        if limits:
            if cuegui.Utils.questionBoxYesNo(self._caller, "Confirm",
                                             "Delete selected limits?",
                                             [limit.data.name for limit in limits]):
                for limit in limits:
                    limit.delete()
                self._update()

    editMaxValue_info = ["Edit Max Value", None, "configure"]
    def editMaxValue(self, rpcObjects=None):
        limits = self._getSelected(rpcObjects)
        if limits:
            current = max([limit.data.max_value for limit in limits])
            title = "Edit Max Value"
            body = "Please enter the new Limit max value:"
            (value, choice) = QtWidgets.QInputDialog.getDouble(self._caller,
                                                               title, body,
                                                               current,
                                                               0, 999999999, 0)
            if choice:
                for limit in limits:
                    self.cuebotCall(limit.setMaxValue,
                                    "Set Max Value on Limit %s Failed" % limit.data.name,
                                    int(value))
                self._update()

    rename_info = ["Rename", None, "configure"]
    def rename(self, rpcObjects=None):
        limits = self._getSelected(rpcObjects)
        if limits and len(limits) == 1:
            title = "Rename a Limit"
            body = "Please enter the new Limit name:"
            (value, choice) = QtWidgets.QInputDialog.getText(self._caller, title, body)
            if choice:
                self.cuebotCall(limits[0].rename, "Rename failed.", value)
            self._update()

    editSoftValue_info = ["Edit Soft Threshold", None, "configure"]
    def editSoftValue(self, rpcObjects=None):
        limits = self._getSelected(rpcObjects)
        if limits:
            current = max(limit.softValue() for limit in limits)
            title = "Edit Soft Threshold"
            body = ("Usage above which only hosts already holding a token may book\n"
                    "(0 or -1 means the same as the max value):")
            (value, choice) = QtWidgets.QInputDialog.getInt(self._caller, title, body,
                                                            current, -1, 999999999)
            if choice:
                for limit in limits:
                    self.cuebotCall(limit.setSoftValue,
                                    "Set Soft Threshold on Limit %s Failed" % limit.name(),
                                    int(value))
                self._update()

    def __setType(self, rpcObjects, limitType):
        limits = self._getSelected(rpcObjects)
        if not limits:
            return
        typeName = limit_pb2.LimitType.Name(limitType).capitalize()
        # Switching the counting unit of an in-use limit moves the usage number a lot at
        # once: FRAME -> HOST frees tokens and the farm surges, HOST -> FRAME can
        # over-saturate it and stall booking until frames drain. Project the new usage so
        # this is an informed decision, not a surprise.
        warnings = []
        for limit in limits:
            if limit.limitType() == limitType or not limit.currentUsage():
                continue
            projected = (limit.hostCount() if limitType == limit_pb2.HOST
                         else limit.settledUsage() + limit.pendingUsage())
            warnings.append("%s: usage now %d, roughly %d of %d after the switch" % (
                limit.name(), limit.currentUsage(), projected, limit.maxValue()))
        if warnings and not cuegui.Utils.questionBoxYesNo(
                self._caller, "Set Limit Type",
                "Change the counting unit of in-use limits to %s?" % typeName, warnings):
            return
        for limit in limits:
            self.cuebotCall(limit.setLimitType,
                            "Set Type on Limit %s Failed" % limit.name(), limitType)
        self._update()

    setTypeFrame_info = ["Per frame", None, "configure"]
    def setTypeFrame(self, rpcObjects=None):
        self.__setType(rpcObjects, limit_pb2.FRAME)

    setTypeHost_info = ["Per host", None, "configure"]
    def setTypeHost(self, rpcObjects=None):
        self.__setType(rpcObjects, limit_pb2.HOST)

    def __setEnforcement(self, rpcObjects, enforcement):
        limits = self._getSelected(rpcObjects)
        for limit in limits:
            self.cuebotCall(limit.setEnforcement,
                            "Set Mode on Limit %s Failed" % limit.name(), enforcement)
        if limits:
            self._update()

    setModeEnforced_info = ["Enforced", None, "configure"]
    def setModeEnforced(self, rpcObjects=None):
        self.__setEnforcement(rpcObjects, limit_pb2.ENFORCED)

    setModeAdvisory_info = ["Advisory", None, "configure"]
    def setModeAdvisory(self, rpcObjects=None):
        self.__setEnforcement(rpcObjects, limit_pb2.ADVISORY)

    setModeDisabled_info = ["Disabled", None, "configure"]
    def setModeDisabled(self, rpcObjects=None):
        self.__setEnforcement(rpcObjects, limit_pb2.DISABLED)

    setReportTimeout_info = ["Set Report Timeout", None, "configure"]
    def setReportTimeout(self, rpcObjects=None):
        limits = self._getSelected(rpcObjects)
        if limits:
            current = max(limit.reportTtl() for limit in limits) // 60
            title = "Set Report Timeout"
            body = ("Minutes after which an external report is considered stale and the\n"
                    "limit stops blocking (0 disables staleness for internal-only "
                    "limits):")
            (value, choice) = QtWidgets.QInputDialog.getInt(self._caller, title, body,
                                                            current, 0, 999999)
            if choice:
                for limit in limits:
                    self.cuebotCall(limit.setReportTtl,
                                    "Set Report Timeout on Limit %s Failed" % limit.name(),
                                    int(value) * 60)
                self._update()

    setFailureRule_info = ["Set Failure Rule", None, "configure"]
    def setFailureRule(self, rpcObjects=None):
        limits = self._getSelected(rpcObjects)
        if limits and len(limits) == 1:
            dialog = cuegui.LimitDialogs.SetFailureRuleDialog(limits[0], self._caller)
            if dialog.exec_():
                self._update()

    showHolds_info = ["Show License Holders", None, "view"]
    def showHolds(self, rpcObjects=None):
        limits = self._getSelected(rpcObjects)
        for limit in limits:
            cuegui.LimitDialogs.LimitHoldsDialog(limit, self._caller).show()

    showBindings_info = ["Show Tagged Layers", None, "view"]
    def showBindings(self, rpcObjects=None):
        limits = self._getSelected(rpcObjects)
        for limit in limits:
            cuegui.LimitDialogs.LimitBindingsDialog(limit, self._caller).show()

    removeAutoTagged_info = ["Remove Auto-Tagged Layers", None, "kill"]
    def removeAutoTagged(self, rpcObjects=None):
        limits = self._getSelected(rpcObjects)
        for limit in limits:
            autoCount = limit.autoLayerCount()
            if not autoCount:
                continue
            if cuegui.Utils.questionBoxYesNo(
                    self._caller, "Remove Auto-Tagged Layers",
                    "Remove %d auto-tagged layers from limit %s?\n"
                    "Spec-declared bindings are untouched." % (autoCount, limit.name())):
                self.cuebotCall(limit.clearBindings,
                                "Removing auto-tagged layers from %s Failed" % limit.name(),
                                [limit_pb2.AUTO])
        if limits:
            self._update()


# pylint: disable=attribute-defined-outside-init
class MenuActions(object):
    """Provides access to common right click actions."""

    def __init__(self, caller, updateCallable, selectedRpcObjectsCallable, sourceCallable = None):
        """
        @param caller: The Widget that is creating the menu
        @type  caller: QWidget
        @param updateCallable: A callable that will update the display
        @type  updateCallable: callable
        @param selectedRpcObjectsCallable: A callable that will return a list of
                                           selected ice objects
        @type  selectedRpcObjectsCallable: callable
        @param sourceCallable: A callable that will return the source of the
                               data. Only required for frames.
        @type  sourceCallable: callable"""
        self.__caller = caller
        self.__updateCallable = updateCallable
        self.__selectedRpcObjectsCallable = selectedRpcObjectsCallable
        self.__sourceCallable = sourceCallable

    def __getArgs(self):
        return self.__caller, self.__updateCallable, self.__selectedRpcObjectsCallable,\
               self.__sourceCallable

    def jobs(self):
        if not hasattr(self, "_jobs"):
            self._jobs = JobActions(*self.__getArgs())
        return self._jobs

    def layers(self):
        if not hasattr(self, "_layers"):
            self._layers = LayerActions(*self.__getArgs())
        return self._layers

    def frames(self):
        if not hasattr(self, "_frames"):
            if not self.__sourceCallable:
                raise ValueError
            self._frames = FrameActions(*self.__getArgs())
        return self._frames

    def shows(self):
        if not hasattr(self, "_shows"):
            self._shows = ShowActions(*self.__getArgs())
        return self._shows

    def rootgroups(self):
        if not hasattr(self, "_rootgroups"):
            self._rootgroups = RootGroupActions(*self.__getArgs())
        return self._rootgroups

    def groups(self):
        if not hasattr(self, "_groups"):
            self._groups = GroupActions(*self.__getArgs())
        return self._groups

    def subscriptions(self):
        if not hasattr(self, "_subscriptions"):
            self._subscriptions = SubscriptionActions(*self.__getArgs())
        return self._subscriptions

    def allocations(self):
        if not hasattr(self, "_allocations"):
            self._allocations = AllocationActions(*self.__getArgs())
        return self._allocations

    def hosts(self):
        if not hasattr(self, "_hosts"):
            self._hosts = HostActions(*self.__getArgs())
        return self._hosts

    def procs(self):
        if not hasattr(self, "_procs"):
            self._procs = ProcActions(*self.__getArgs())
        return self._procs

    def dependencies(self):
        if not hasattr(self, "_dependencies"):
            self._dependencies = DependenciesActions(*self.__getArgs())
        return self._dependencies

    def filters(self):
        if not hasattr(self, "_filters"):
            self._filters = FilterActions(*self.__getArgs())
        return self._filters

    def matchers(self):
        if not hasattr(self, "_matchers"):
            self._matchers = MatcherActions(*self.__getArgs())
        return self._matchers

    def actions(self):
        if not hasattr(self, "_actions"):
            self._actions = ActionActions(*self.__getArgs())
        return self._actions

    def tasks(self):
        if not hasattr(self, "_tasks"):
            self._tasks = TaskActions(*self.__getArgs())
        return self._tasks

    def limits(self):
        if not hasattr(self, "_limits"):
            self._limits = LimitActions(*self.__getArgs())
        return self._limits
