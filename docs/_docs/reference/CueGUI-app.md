---
title: "CueGUI app"
layout: default
parent: Reference
nav_order: 10
linkTitle: "CueGUI app"
date: 2019-02-22
description: >
  Interact with CueGUI
---

# CueGUI app

### Interact with CueGUI

---

This page describes the main functions of CueGUI, the OpenCue graphical user
interface for artists.

Within the *Monitor Jobs* view, there are two main sections. The top section
shows loaded jobs. Double-clicking on a job populates the bottom section with
the job details. These details are broken out by layers and frames. Hovering
over any of the column headers displays an explanation for the column.

The following screenshot displays the CueGUI *Monitor Jobs* view:

![CueGUI Monitor Jobs view](/assets/images/cuegui_monitor_jobs.png)

## Booking to your local workstation

Booking to your local machine is a useful way to fast-track a render or run
quick tests. You can book to your local machine from the *Assign Local Cores*
dialog. To launch the dialog, right-click on a job in the *Monitor Jobs* view
and select **Use local cores...**.

The following screenshot displays the CueGUI *Assign Local Cores* dialog:

![CueGUI Assign Local Cores dialog](/assets/images/cuegui_use_local.png)

## Viewing logs

To view the log for a frame, double-click on the frame.

To open the log in an external text editor, right-click on the frame and select
**View Log**.

To configure the external text editor, update the value of your `EDITOR`
environment variable. `cuegui/Constants.py` also defines a default editor if the
value of the `EDITOR` variable isn't set.

## Copying names to clipboard

CueGUI provides convenient copy buttons to quickly copy job, layer, and frame names to your system clipboard. This feature is useful for:

- Sharing job references with team members
- Creating reports or documentation
- Using names in scripts or other tools
- Quick reference when switching between applications

### Copying job names

To copy a job name to the clipboard, right-click on a job in the *Monitor Jobs* view and select **Copy Job Name**. The exact job name will be copied to your clipboard.

![Copy Job Name context menu](/assets/images/cuegui/cuetopia/cuegui_copy_job_name.png)

### Copying layer names

To copy a layer name, right-click on a layer in the job details view and select **Copy Layer Name**. This copies the layer name to your clipboard.

![Copy Layer Name context menu](/assets/images/cuegui/cuetopia/cuegui_copy_layer_name.png)

### Copying frame names

To copy a frame name, right-click on a frame in the frame list and select **Copy Frame Name**. The frame name will be copied to your clipboard.

![Copy Frame Name context menu](/assets/images/cuegui/cuetopia/cuegui_copy_frame_name.png)

All copy buttons use the same icon as the "Copy Log Path" feature for visual consistency. When multiple items are selected, all selected names will be copied to the clipboard separated by spaces.

## Managing frames and jobs

The Monitor Jobs toolbar provides action buttons for managing jobs and frames:

*   **Eat Dead Frames** - Eats all dead frames for selected jobs to free scheduling resources. Eating a frame stops rendering and marks it as complete without retrying.
*   **Retry Dead Frames** - Retries all dead frames for selected jobs. Retrying requeues failed frames to run again.
*   **Kill Jobs** - Kill selected jobs and their running frames. Stops all processing for the selected jobs.
*   **Pause Jobs** - Pause selected job. No new frames will start on paused jobs.
*   **Unpause Jobs** - Unpause selected jobs. Resumes processing of paused jobs.

Individual frame management options are also available through right-click context menus:

*   **Retry** - Retrying a frame stops rendering and retries the frame on another proc.
*   **Eat** - Eating a frame stops rendering and doesn't try to continue processing the frame.
*   **Kill** - Killing a frame stops rendering and books to another proc.

Right-clicking jobs in the *Monitor Jobs* and *Monitor Cue* views, or layers in the job details view, offers two ways to retry the frames that did not succeed:

*   **Retry Unsuccessful Frames** - Retries both the dead and the eaten frames. Shown when the selection has dead or eaten frames, including a finished job whose frames were eaten.
*   **Retry Dead Frames** - Retries only the dead frames. Shown when the selection has dead frames.

Retrying moves a finished job back to pending. While `finished_jobs_readonly.frame` is `true` in the CueGUI config, **Retry Unsuccessful Frames** is disabled on finished jobs in the job views. While `finished_jobs_readonly.layer` is `true`, the layer view disables its retry options on finished jobs. Cuebot enforces the same protection separately through `frame.finished_jobs_readonly` and `layer.finished_jobs_readonly` in `opencue.properties`.

## Rendering and staggering frames

To reorder the way frames are rendered, right-click on either the job or the
layer and select **Reorder Frames**:

1.  Select the frame range to be reordered.
1.  Select the order: First, Last, Reverse.

To stagger frames, right-click on either the job or the layer and select
**Stagger Frames**:

1.  Select the frame range to be staggered.
1.  Select the increment to be staggered.

## Previewing frames

To preview the output of a running frame, right-click on the frame and select
either **Preview Main** or **Preview All**:

*   Preview Main - Previews the primary output of an Arnold render.
*   Preview All - Previews all the Arbitrary Output Variables (AOV) of an Arnold
    render.

## Leaving comments on jobs

You can add and manage comments for individual jobs from the *Comments* dialog.
To open the dialog right-click on a job in the *Monitor Jobs* view and select
**Comments...**.

The following screenshot displays the CueGUI *Comments* dialog:

![CueGUI Comments dialog](/assets/images/cuegui_comments.png)

## Searching for jobs

In the top-left there is a search box to load jobs:

![CueGUI search box](/assets/images/cuegui_search.png)

You can perform the following tasks from the search box:

*   To display a list of all the running jobs for a shot, type in the shot name.
*   To display a list of all of a user's jobs, type in a username.
*   To autoload your own jobs, check the **Autoload Mine** box.
*   To load finished jobs from the last 3 days, check the **Load Finished** box.
*   To group dependent jobs together, check the **Group Dependent** box.
*   Search supports regular expressions for complex pattern matching.

## Managing hosts

To view and manage available render machines, click ***Views/Plugins** >
**Cuecommander** and select the **Monitor Host** plugin. This view displays a
list of render *Hosts* and a list of active *Procs*.

To manage a render host, right-click on the host name and select one of the
available actions. Some of the common actions include:

*   Restarting the host
*   Changing the tags on the host
*   Changing the allocation associated with the host
*   Locking/Unlocking the host
*   Taking ownership of a NIMBY-locked host that is currently deeded to
    another user (enabled only when a single NIMBY-locked host is selected)

## Managing services

To edit and add services to OpenCue:

1.  Click **Views/Plugins** > **Services** and select the **Services** plugin.

    From this view, you can add or select a service to edit.

1.  Select a service from the list on the left.

    You can modify the CPU, memory, and GPU requirements. You can also define
    the *tags* associated with this service.

    Turn on **Email on Failing Job** to send an email when a job stops running
    (nothing left waiting, running or checkpointing) with dead frames in a
    layer that uses this service. It goes to the job's configured email
    addresses, or to the job owner's address only if the job has none. Cuebot
    attempts the email at most once per run of the job, and delivery is not
    guaranteed: if sending fails, the failure is logged and that run's email is
    not retried. Retried frames that fail again start a new run, which gets its
    own attempt. A show's service override takes precedence over this setting.

1.  Click **Save** to push your changes to Cuebot.
