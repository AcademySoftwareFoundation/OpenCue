#!/usr/bin/env python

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

"""Unit and transport tests for opencue_proto.rpc HTTP/2 engine."""

from __future__ import absolute_import
from __future__ import division
from __future__ import print_function

from concurrent import futures
import gzip
import socket
import struct
import threading
import time
import unittest
from urllib.parse import quote

import h2.config
import h2.connection
import h2.errors
import h2.events
import h2.exceptions

from opencue_proto import cue_pb2
from opencue_proto import host_pb2
from opencue_proto import rpc

_CueStub = rpc.stub_factory(cue_pb2, "CueInterface")
_HostStub = rpc.stub_factory(host_pb2, "HostInterface")


# pylint: disable=too-few-public-methods
class _MiniHttp2GrpcServer(object):
    """Minimal HTTP/2 gRPC test server for low-level transport tests."""

    def __init__(self, handler, on_conn_close=None):
        self._handler = handler
        self._on_conn_close = on_conn_close
        self._sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        self._sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        self._sock.bind(("127.0.0.1", 0))
        self._sock.listen(16)
        self._sock.settimeout(0.2)
        self.port = self._sock.getsockname()[1]
        self.connection_count = 0
        self._stop = threading.Event()
        self._threads = []
        self._accept_thread = threading.Thread(target=self._accept_loop, daemon=True)
        self._accept_thread.start()

    def _accept_loop(self):
        while not self._stop.is_set():
            try:
                conn_sock, _ = self._sock.accept()
            except socket.timeout:
                continue
            except OSError:
                break
            self.connection_count += 1
            t = threading.Thread(target=self._serve_conn, args=(conn_sock,), daemon=True)
            t.start()
            self._threads.append(t)

    # pylint: disable=too-many-branches
    def _send_grpc_response(self, conn_sock, conn, stream_id, status, message, resp_payload):
        if status != rpc.StatusCode.OK:
            trailers = [
                (":status", "200"),
                ("content-type", "application/grpc"),
                ("grpc-status", str(int(status))),
            ]
            if message:
                trailers.append(("grpc-message", quote(message)))
            conn.send_headers(stream_id, trailers, end_stream=True)
            out = conn.data_to_send()
            if out:
                conn_sock.sendall(out)
            return

        conn.send_headers(
            stream_id,
            [(":status", "200"), ("content-type", "application/grpc")],
        )
        framed = struct.pack(">BI", 0, len(resp_payload)) + resp_payload
        offset = 0
        while offset < len(framed):
            win = conn.local_flow_control_window(stream_id)
            while win <= 0 and not self._stop.is_set():
                out = conn.data_to_send()
                if out:
                    conn_sock.sendall(out)
                try:
                    more = conn_sock.recv(65536)
                except socket.timeout:
                    continue
                if not more:
                    return
                for ev2 in conn.receive_data(more):
                    if (isinstance(ev2, h2.events.DataReceived)
                            and ev2.flow_controlled_length):
                        conn.acknowledge_received_data(
                            ev2.flow_controlled_length, ev2.stream_id
                        )
                win = conn.local_flow_control_window(stream_id)
            if self._stop.is_set():
                return
            chunk = min(win, conn.max_outbound_frame_size, len(framed) - offset)
            conn.send_data(stream_id, framed[offset:offset + chunk])
            offset += chunk
            out = conn.data_to_send()
            if out:
                conn_sock.sendall(out)
        conn.send_headers(stream_id, [("grpc-status", "0")], end_stream=True)
        out = conn.data_to_send()
        if out:
            conn_sock.sendall(out)

    def _handle_event(self, event, streams, conn, conn_sock):
        if isinstance(event, h2.events.RequestReceived):
            streams[event.stream_id] = {
                "headers": dict(event.headers),
                "chunks": [],
            }
            return False

        if isinstance(event, h2.events.DataReceived):
            if event.stream_id in streams and event.data:
                streams[event.stream_id]["chunks"].append(event.data)
            if event.flow_controlled_length:
                conn.acknowledge_received_data(event.flow_controlled_length, event.stream_id)
                out = conn.data_to_send()
                if out:
                    conn_sock.sendall(out)
            return False

        if isinstance(event, h2.events.StreamEnded):
            stream = streams.pop(event.stream_id)
            body = b"".join(stream["chunks"])
            req_payload = body[5:] if len(body) >= 5 else b""
            status, msg, resp_payload, close_after = self._handler(
                stream["headers"], req_payload
            )
            self._send_grpc_response(
                conn_sock, conn, event.stream_id, status, msg, resp_payload
            )
            return close_after

        return False

    def _serve_conn(self, conn_sock):
        conn_sock.settimeout(0.2)
        conn = h2.connection.H2Connection(
            config=h2.config.H2Configuration(client_side=False, header_encoding="utf-8")
        )
        conn.initiate_connection()
        try:
            conn_sock.sendall(conn.data_to_send())
            streams = {}
            while not self._stop.is_set():
                try:
                    raw = conn_sock.recv(65536)
                except socket.timeout:
                    continue
                if not raw:
                    break
                events = conn.receive_data(raw)
                out = conn.data_to_send()
                if out:
                    conn_sock.sendall(out)
                for event in events:
                    if self._handle_event(event, streams, conn, conn_sock):
                        time.sleep(0.05)
                        return
        except (OSError, h2.exceptions.H2Error):
            pass
        finally:
            try:
                conn_sock.close()
            except OSError:
                pass
            if self._on_conn_close is not None:
                self._on_conn_close()

    def stop(self):
        self._stop.set()
        try:
            self._sock.close()
        except OSError:
            pass
        self._accept_thread.join(timeout=1.0)


class RpcTransportTests(unittest.TestCase):
    """Transport and protocol tests for opencue_proto.rpc."""

    def test_unary_rpc_and_connection_pooling(self):
        received_paths = []

        def handler(headers, payload):
            received_paths.append(headers[":path"])
            cue_pb2.CueGetSystemStatsRequest.FromString(payload)
            resp = cue_pb2.CueGetSystemStatsResponse(
                stats=cue_pb2.SystemStats(manage_waiting=42, booked_procs=7)
            )
            return rpc.StatusCode.OK, "", resp.SerializeToString(), False

        srv = _MiniHttp2GrpcServer(handler)
        channel = rpc.insecure_channel("127.0.0.1:%d" % srv.port)
        try:
            stub = _CueStub(channel)
            resp1 = stub.GetSystemStats(cue_pb2.CueGetSystemStatsRequest(), timeout=5)
            resp2 = stub.GetSystemStats(cue_pb2.CueGetSystemStatsRequest(), timeout=5)
            self.assertEqual(42, resp1.stats.manage_waiting)
            self.assertEqual(7, resp2.stats.booked_procs)
            self.assertEqual(
                ["/cue.CueInterface/GetSystemStats", "/cue.CueInterface/GetSystemStats"],
                received_paths,
            )
            self.assertEqual(1, srv.connection_count)
        finally:
            channel.close()
            srv.stop()

    def test_large_payload_flow_control(self):
        hosts = [
            host_pb2.Host(id="id-%04d" % i, name="host-%04d-" % i + ("x" * 180))
            for i in range(900)
        ]
        large_resp = host_pb2.HostGetHostsResponse(hosts=host_pb2.HostSeq(hosts=hosts))
        self.assertGreater(len(large_resp.SerializeToString()), 150000)

        def handler(_headers, payload):
            req = host_pb2.HostGetHostsRequest.FromString(payload)
            self.assertGreater(len(req.r.hosts), 10)
            return rpc.StatusCode.OK, "", large_resp.SerializeToString(), False

        srv = _MiniHttp2GrpcServer(handler)
        channel = rpc.insecure_channel("127.0.0.1:%d" % srv.port)
        try:
            stub = _HostStub(channel)
            req = host_pb2.HostGetHostsRequest()
            req.r.hosts.extend(["h-%04d-%s" % (i, "y" * 200) for i in range(450)])
            self.assertGreater(len(req.SerializeToString()), 80000)
            resp = stub.GetHosts(req, timeout=10)
            self.assertEqual(900, len(resp.hosts.hosts))
            self.assertEqual("id-0899", resp.hosts.hosts[-1].id)
        finally:
            channel.close()
            srv.stop()

    def test_non_ok_status_and_percent_encoded_details(self):
        def handler(_headers, _payload):
            return (
                rpc.StatusCode.NOT_FOUND,
                "Job not found: my_job%42",
                b"",
                False,
            )

        srv = _MiniHttp2GrpcServer(handler)
        channel = rpc.insecure_channel("127.0.0.1:%d" % srv.port)
        try:
            stub = _CueStub(channel)
            with self.assertRaises(rpc.RpcError) as ctx:
                stub.GetSystemStats(cue_pb2.CueGetSystemStatsRequest(), timeout=5)
            self.assertEqual(rpc.StatusCode.NOT_FOUND, ctx.exception.code())
            self.assertEqual("Job not found: my_job%42", ctx.exception.details())
        finally:
            channel.close()
            srv.stop()

    def test_timeout_raises_deadline_exceeded(self):
        release = threading.Event()

        def slow_handler(_headers, _payload):
            release.wait(timeout=5.0)
            return rpc.StatusCode.OK, "", b"", False

        srv = _MiniHttp2GrpcServer(slow_handler)
        channel = rpc.insecure_channel("127.0.0.1:%d" % srv.port)
        try:
            stub = _CueStub(channel)
            with self.assertRaises(rpc.RpcError) as ctx:
                stub.GetSystemStats(cue_pb2.CueGetSystemStatsRequest(), timeout=0.05)
            self.assertEqual(rpc.StatusCode.DEADLINE_EXCEEDED, ctx.exception.code())
        finally:
            release.set()
            channel.close()
            srv.stop()

    def test_max_message_length_enforced(self):
        def handler(_headers, _payload):
            resp = host_pb2.HostGetHostsResponse(
                hosts=host_pb2.HostSeq(
                    hosts=[host_pb2.Host(id="h1", name="host-name-exceeds-limit")]
                )
            )
            return rpc.StatusCode.OK, "", resp.SerializeToString(), False

        srv = _MiniHttp2GrpcServer(handler)
        send_limited = rpc.insecure_channel(
            "127.0.0.1:%d" % srv.port, options=[("grpc.max_send_message_length", 5)]
        )
        recv_limited = rpc.insecure_channel(
            "127.0.0.1:%d" % srv.port, options=[("grpc.max_receive_message_length", 5)]
        )
        try:
            send_stub = _HostStub(send_limited)
            req = host_pb2.HostGetHostsRequest()
            req.r.hosts.append("longer-than-five-bytes")
            with self.assertRaises(rpc.RpcError) as send_ctx:
                send_stub.GetHosts(req, timeout=5)
            self.assertEqual(rpc.StatusCode.RESOURCE_EXHAUSTED, send_ctx.exception.code())

            recv_stub = _HostStub(recv_limited)
            with self.assertRaises(rpc.RpcError) as recv_ctx:
                recv_stub.GetHosts(host_pb2.HostGetHostsRequest(), timeout=5)
            self.assertEqual(rpc.StatusCode.RESOURCE_EXHAUSTED, recv_ctx.exception.code())
        finally:
            send_limited.close()
            recv_limited.close()
            srv.stop()

    def test_stale_pooled_connection_reconnects(self):
        calls = [0]
        socket_closed_event = threading.Event()

        def handler(_headers, _payload):
            calls[0] += 1
            resp = cue_pb2.CueGetSystemStatsResponse(
                stats=cue_pb2.SystemStats(booked_procs=calls[0])
            )
            return rpc.StatusCode.OK, "", resp.SerializeToString(), (calls[0] == 1)

        srv = _MiniHttp2GrpcServer(
            handler, on_conn_close=lambda: socket_closed_event.set()
        )
        channel = rpc.insecure_channel("127.0.0.1:%d" % srv.port)
        try:
            stub = _CueStub(channel)
            first = stub.GetSystemStats(cue_pb2.CueGetSystemStatsRequest(), timeout=5)
            self.assertTrue(socket_closed_event.wait(timeout=2.0))
            second = stub.GetSystemStats(cue_pb2.CueGetSystemStatsRequest(), timeout=5)
            self.assertEqual(1, first.stats.booked_procs)
            self.assertEqual(2, second.stats.booked_procs)
            self.assertEqual(2, srv.connection_count)
        finally:
            channel.close()
            srv.stop()

    def test_zero_max_message_length_limits(self):
        with self.assertRaises(rpc.RpcError) as ctx:
            rpc._unframe_message(struct.pack(">BI", 0, 1) + b"x", max_length=0)
        self.assertEqual(rpc.StatusCode.RESOURCE_EXHAUSTED, ctx.exception.code())
        self.assertEqual(b"", rpc._unframe_message(struct.pack(">BI", 0, 0), max_length=0))

        with self.assertRaises(rpc.RpcError) as gzip_ctx:
            rpc._unframe_message(
                struct.pack(">BI", 1, len(gzip.compress(b"x"))) + gzip.compress(b"x"),
                encoding="gzip",
                max_length=0,
            )
        self.assertEqual(rpc.StatusCode.RESOURCE_EXHAUSTED, gzip_ctx.exception.code())
        empty_gz = gzip.compress(b"")
        self.assertEqual(
            b"",
            rpc._unframe_message(
                struct.pack(">BI", 1, len(empty_gz)) + empty_gz,
                encoding="gzip",
                max_length=0,
            ),
        )

    def test_gzip_decompression_validation_and_multi_member(self):
        with self.assertRaises(rpc.RpcError) as empty_ctx:
            rpc._unframe_message(struct.pack(">BI", 1, 0), encoding="gzip")
        self.assertEqual(rpc.StatusCode.INTERNAL, empty_ctx.exception.code())

        part1 = gzip.compress(b"a" * 70000)
        part2 = gzip.compress(b"")
        part3 = gzip.compress(b"b" * 70000)
        combined = part1 + part2 + part3
        self.assertEqual(
            (b"a" * 70000) + (b"b" * 70000),
            rpc._decompress_gzip_bounded(combined, max_length=140000),
        )
        with self.assertRaises(rpc.RpcError) as limit_ctx:
            rpc._decompress_gzip_bounded(combined, max_length=139999)
        self.assertEqual(rpc.StatusCode.RESOURCE_EXHAUSTED, limit_ctx.exception.code())

    def test_initial_grpc_status_without_end_stream_not_success(self):
        def accept_one(listen_sock):
            conn_sock, _ = listen_sock.accept()
            conn = h2.connection.H2Connection(
                config=h2.config.H2Configuration(client_side=False, header_encoding="utf-8")
            )
            conn.initiate_connection()
            conn_sock.sendall(conn.data_to_send())
            stream_id = None
            while stream_id is None:
                raw = conn_sock.recv(65536)
                for ev in conn.receive_data(raw):
                    if isinstance(ev, h2.events.RequestReceived):
                        stream_id = ev.stream_id
                out = conn.data_to_send()
                if out:
                    conn_sock.sendall(out)
            conn.send_headers(
                stream_id,
                [(":status", "200"), ("content-type", "application/grpc"), ("grpc-status", "0")],
                end_stream=False,
            )
            resp = cue_pb2.CueGetSystemStatsResponse().SerializeToString()
            conn.send_data(stream_id, struct.pack(">BI", 0, len(resp)) + resp, end_stream=False)
            conn_sock.sendall(conn.data_to_send())
            conn_sock.close()

        lsock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        lsock.bind(("127.0.0.1", 0))
        lsock.listen(4)
        port = lsock.getsockname()[1]
        t = threading.Thread(target=accept_one, args=(lsock,), daemon=True)
        t.start()
        channel = rpc.insecure_channel("127.0.0.1:%d" % port)
        try:
            stub = _CueStub(channel)
            with self.assertRaises(rpc.RpcError) as ctx:
                stub.GetSystemStats(cue_pb2.CueGetSystemStatsRequest(), timeout=5)
            self.assertEqual(rpc.StatusCode.UNAVAILABLE, ctx.exception.code())
        finally:
            channel.close()
            lsock.close()
            t.join(timeout=1.0)

    def test_initial_grpc_status_without_end_stream_reset_and_no_trailers(self):
        def accept_mode(listen_sock, mode):
            conn_sock, _ = listen_sock.accept()
            conn = h2.connection.H2Connection(
                config=h2.config.H2Configuration(client_side=False, header_encoding="utf-8")
            )
            conn.initiate_connection()
            conn_sock.sendall(conn.data_to_send())
            stream_id = None
            while stream_id is None:
                raw = conn_sock.recv(65536)
                for ev in conn.receive_data(raw):
                    if isinstance(ev, h2.events.RequestReceived):
                        stream_id = ev.stream_id
                out = conn.data_to_send()
                if out:
                    conn_sock.sendall(out)
            conn.send_headers(
                stream_id,
                [(":status", "200"), ("content-type", "application/grpc"), ("grpc-status", "0")],
                end_stream=False,
            )
            resp = cue_pb2.CueGetSystemStatsResponse().SerializeToString()
            if mode == "end_without_trailers":
                conn.send_data(stream_id, struct.pack(">BI", 0, len(resp)) + resp, end_stream=True)
            else:
                conn.reset_stream(stream_id, error_code=h2.errors.ErrorCodes.CANCEL)
            conn_sock.sendall(conn.data_to_send())
            time.sleep(0.05)
            conn_sock.close()

        for mode, expected_code in (
            ("end_without_trailers", rpc.StatusCode.INTERNAL),
            ("reset_after_initial_status", rpc.StatusCode.CANCELLED),
        ):
            lsock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
            lsock.bind(("127.0.0.1", 0))
            lsock.listen(4)
            port = lsock.getsockname()[1]
            t = threading.Thread(target=accept_mode, args=(lsock, mode), daemon=True)
            t.start()
            channel = rpc.insecure_channel("127.0.0.1:%d" % port)
            try:
                stub = _CueStub(channel)
                with self.assertRaises(rpc.RpcError) as ctx:
                    stub.GetSystemStats(cue_pb2.CueGetSystemStatsRequest(), timeout=5)
                self.assertEqual(expected_code, ctx.exception.code())
            finally:
                channel.close()
                lsock.close()
                t.join(timeout=1.0)

    def test_early_response_closes_unfinished_upload_stream(self):
        received_rst = threading.Event()

        def accept_one(listen_sock):
            conn_sock, _ = listen_sock.accept()
            conn_sock.settimeout(2.0)
            conn = h2.connection.H2Connection(
                config=h2.config.H2Configuration(client_side=False, header_encoding="utf-8")
            )
            conn.initiate_connection()
            conn.update_settings({h2.settings.SettingCodes.INITIAL_WINDOW_SIZE: 1024})
            conn_sock.sendall(conn.data_to_send())
            responded = False
            while not received_rst.is_set():
                try:
                    raw = conn_sock.recv(65536)
                except socket.timeout:
                    break
                if not raw:
                    break
                for ev in conn.receive_data(raw):
                    if isinstance(ev, h2.events.DataReceived) and not responded:
                        responded = True
                        conn.send_headers(
                            ev.stream_id,
                            [
                                (":status", "200"),
                                ("content-type", "application/grpc"),
                                ("grpc-status", str(int(rpc.StatusCode.PERMISSION_DENIED))),
                                ("grpc-message", "denied"),
                            ],
                            end_stream=True,
                        )
                    elif isinstance(ev, h2.events.StreamReset):
                        received_rst.set()
                out = conn.data_to_send()
                if out:
                    conn_sock.sendall(out)
            conn_sock.close()

        lsock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        lsock.bind(("127.0.0.1", 0))
        lsock.listen(4)
        port = lsock.getsockname()[1]
        t = threading.Thread(target=accept_one, args=(lsock,), daemon=True)
        t.start()
        channel = rpc.insecure_channel("127.0.0.1:%d" % port)
        try:
            stub = _HostStub(channel)
            req = host_pb2.HostGetHostsRequest()
            req.r.hosts.extend(["h-%04d-%s" % (i, "y" * 200) for i in range(450)])
            with self.assertRaises(rpc.RpcError) as ctx:
                stub.GetHosts(req, timeout=5)
            self.assertEqual(rpc.StatusCode.PERMISSION_DENIED, ctx.exception.code())
            self.assertTrue(received_rst.wait(timeout=2.0))
        finally:
            channel.close()
            lsock.close()
            t.join(timeout=1.0)

    # pylint: disable=too-many-branches
    def test_server_http_415_and_graceful_stop_and_zero_limits(self):
        class _Servicer(object):
            def __init__(self):
                self.started = threading.Event()
                self.release = threading.Event()

            def GetSystemStats(self, _request, _ctx):
                self.started.set()
                self.release.wait()
                return cue_pb2.CueGetSystemStatsResponse(
                    stats=cue_pb2.SystemStats(booked_procs=99)
                )

            def GetHosts(self, _request, _ctx):
                return host_pb2.HostGetHostsResponse()

        servicer = _Servicer()
        pool = futures.ThreadPoolExecutor(max_workers=4)
        srv = rpc.server(pool, options=[("grpc.max_receive_message_length", 0)])
        srv.add_service(cue_pb2, "CueInterface", servicer)
        srv.add_service(host_pb2, "HostInterface", servicer)
        port = srv.add_insecure_port("127.0.0.1:0")
        srv.start()

        channel = rpc.insecure_channel(
            "127.0.0.1:%d" % port,
            options=[
                ("grpc.max_send_message_length", 0),
                ("grpc.max_receive_message_length", 0),
            ],
        )
        channel2 = rpc.insecure_channel("127.0.0.1:%d" % port)
        try:
            # Empty message allowed when max message length == 0; non-empty rejected.
            host_stub = _HostStub(channel)
            host_stub.GetHosts(host_pb2.HostGetHostsRequest(), timeout=5)
            host_stub2 = _HostStub(channel2)
            host_stub2.GetHosts(host_pb2.HostGetHostsRequest(), timeout=5)
            bad_req = host_pb2.HostGetHostsRequest()
            bad_req.r.hosts.append("abc")
            with self.assertRaises(rpc.RpcError) as send_err:
                host_stub.GetHosts(bad_req, timeout=5)
            self.assertEqual(rpc.StatusCode.RESOURCE_EXHAUSTED, send_err.exception.code())

            servicer.release.set()
            with self.assertRaises(rpc.RpcError) as recv_err:
                _CueStub(channel).GetSystemStats(cue_pb2.CueGetSystemStatsRequest(), timeout=5)
            self.assertEqual(rpc.StatusCode.RESOURCE_EXHAUSTED, recv_err.exception.code())
            servicer.started.clear()
            servicer.release.clear()

            # Unsupported content-type returns HTTP 415 even with body exceeding zero limit.
            raw_sock = socket.create_connection(("127.0.0.1", port), timeout=5)
            try:
                h2c = h2.connection.H2Connection(
                    config=h2.config.H2Configuration(client_side=True, header_encoding="utf-8")
                )
                h2c.initiate_connection()
                h2c.send_headers(
                    1,
                    [
                        (":method", "POST"),
                        (":path", "/cue.CueInterface/GetSystemStats"),
                        (":scheme", "http"),
                        (":authority", "127.0.0.1:%d" % port),
                        ("content-type", "application/json"),
                    ],
                    end_stream=False,
                )
                h2c.send_data(1, b'{"invalid": "media_type"}', end_stream=True)
                raw_sock.sendall(h2c.data_to_send())
                resp_status = None
                resp_ended = False
                while not resp_ended:
                    chunk = raw_sock.recv(65536)
                    if not chunk:
                        self.fail(
                            "Unexpected EOF before END_STREAM (observed status=%r)"
                            % (resp_status,)
                        )
                    events = h2c.receive_data(chunk)
                    for ev in events:
                        if isinstance(ev, h2.events.ResponseReceived):
                            resp_status = dict(ev.headers).get(":status")
                        elif isinstance(ev, h2.events.StreamEnded):
                            resp_ended = True
                    out = h2c.data_to_send()
                    if out:
                        raw_sock.sendall(out)
                self.assertEqual("415", resp_status)
            finally:
                raw_sock.close()

            # Graceful stop keeps reader alive for in-flight RPC and rejects new dispatches.
            cue_stub = _CueStub(channel2)
            inflight_result = []
            inflight_err = []

            def run_inflight():
                try:
                    inflight_result.append(
                        cue_stub.GetSystemStats(cue_pb2.CueGetSystemStatsRequest(), timeout=5)
                    )
                except Exception as exc:  # pylint: disable=broad-except
                    inflight_err.append(exc)

            t_call = threading.Thread(target=run_inflight, daemon=True)
            t_call.start()
            self.assertTrue(servicer.started.wait(timeout=5.0))
            # Open a second pooled connection on channel2 before stopping the listener.
            host_stub2.GetHosts(host_pb2.HostGetHostsRequest(), timeout=5)

            stop_started = threading.Event()
            stop_done = threading.Event()

            def run_stop():
                stop_started.set()
                srv.stop(grace=30.0)
                stop_done.set()

            t_stop = threading.Thread(target=run_stop, daemon=True)
            t_stop.start()
            self.assertTrue(stop_started.wait(timeout=5.0))
            stop_deadline = time.monotonic() + 5.0
            while not srv.is_stopped and time.monotonic() < stop_deadline:
                time.sleep(0.01)
            self.assertTrue(srv.is_stopped)
            self.assertFalse(srv.is_closing)

            try:
                with self.assertRaises(rpc.RpcError) as stop_reject:
                    host_stub2.GetHosts(host_pb2.HostGetHostsRequest(), timeout=5)
                self.assertEqual(rpc.StatusCode.UNAVAILABLE, stop_reject.exception.code())
                self.assertEqual("Server is stopping", stop_reject.exception.details())
            finally:
                servicer.release.set()

            t_call.join(timeout=5.0)
            t_stop.join(timeout=5.0)
            self.assertTrue(stop_done.is_set())
            self.assertEqual([], inflight_err)
            self.assertEqual(99, inflight_result[0].stats.booked_procs)
        finally:
            servicer.release.set()
            channel.close()
            channel2.close()
            srv.stop(grace=0)
            pool.shutdown(wait=True)


if __name__ == "__main__":
    unittest.main()
