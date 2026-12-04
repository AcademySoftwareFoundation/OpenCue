
/*
 * Copyright Contributors to the OpenCue Project
 *
 * Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except
 * in compliance with the License. You may obtain a copy of the License at
 *
 * http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software distributed under the License
 * is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express
 * or implied. See the License for the specific language governing permissions and limitations under
 * the License.
 */

package com.imageworks.spcue.dispatcher.commands;

import com.imageworks.spcue.dispatcher.HostReportHandler;
import com.imageworks.spcue.grpc.report.BootReport;
import com.imageworks.spcue.grpc.report.HostReport;

/**
 * A command for handling a host report.
 *
 * @category command
 */
public class DispatchHandleHostReport extends KeyRunnable {

    private volatile HostReport hostReport;
    private final boolean isBootReport;
    private HostReportHandler hostReportHandler;
    public volatile int reportTime = (int) (System.currentTimeMillis() / 1000);

    public DispatchHandleHostReport(HostReport report, HostReportHandler rqdReportManager) {
        super("disp_handle_host_report_" + report.hashCode() + "_" + rqdReportManager.hashCode());
        this.hostReport = report;
        this.isBootReport = false;
        this.hostReportHandler = rqdReportManager;
    }

    public DispatchHandleHostReport(BootReport report, HostReportHandler rqdReportManager) {
        super("disp_handle_host_report_" + report.hashCode() + "_" + rqdReportManager.hashCode());
        HostReport hostReport = HostReport.newBuilder().setHost(report.getHost())
                .setCoreInfo(report.getCoreInfo()).build();

        this.hostReport = hostReport;
        this.isBootReport = true;
        this.hostReportHandler = rqdReportManager;
    }

    public void run() {
        new DispatchCommandTemplate() {
            public void wrapDispatchCommand() {
                hostReportHandler.handleHostReport(hostReport, isBootReport);
            }
        }.execute();
    }

    public synchronized void updateReportTime() {
        reportTime = (int) (System.currentTimeMillis() / 1000);
    }

    public HostReport getHostReport() {
        return hostReport;
    }

    /**
     * Replaces the report this task will handle with a newer one from the same host. Only valid
     * before the task starts running.
     *
     * @param newer the newer report
     */
    public void replaceHostReport(HostReport newer) {
        this.hostReport = newer;
    }

    public String getHostname() {
        return hostReport.getHost().getName();
    }

    public boolean isBootReport() {
        return isBootReport;
    }
}
