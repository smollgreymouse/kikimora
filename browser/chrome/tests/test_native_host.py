from __future__ import annotations

import importlib.util
import io
import json
import pathlib
import socket
import struct
import tempfile
import threading
import unittest
from unittest import mock

HOST_PATH = pathlib.Path(__file__).parents[1] / "native-host" / "kikimora_native_host.py"
SPEC = importlib.util.spec_from_file_location("kikimora_native_host", HOST_PATH)
assert SPEC and SPEC.loader
host = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(host)


class NativeHostTests(unittest.TestCase):
    def test_domain_normalization(self):
        self.assertEqual(host.normalize_domain(" GitLab.Example.COM. "), "gitlab.example.com")
        self.assertEqual(host.normalize_domain("*.example.com"), "*.example.com")

    def test_domain_rejects_urls_and_shell_text(self):
        for value in ("https://example.com", "example.com/path", "example.com;id", "localhost"):
            with self.subTest(value=value):
                with self.assertRaises(host.RequestError):
                    host.normalize_domain(value)

    def test_entry_validation_accepts_domains_ips_and_cidrs(self):
        self.assertEqual(host.normalize_entry("Example.COM"), "example.com")
        self.assertEqual(host.normalize_entry("*.example.com"), "*.example.com")
        self.assertEqual(host.normalize_entry("203.0.113.7"), "203.0.113.7")
        self.assertEqual(host.normalize_entry("203.0.113.0/24"), "203.0.113.0/24")
        self.assertEqual(host.normalize_entry("2001:db8::/32"), "2001:db8::/32")
        for value in ("", "# comment", "example.com;id", "http://example.com", "example.com/33"):
            with self.subTest(value=value):
                with self.assertRaises(host.RequestError):
                    host.normalize_entry(value)

    def test_role_validation(self):
        self.assertEqual(host.normalize_role("frankfurt"), "frankfurt")
        self.assertEqual(host.normalize_role("role-a_1"), "role-a_1")
        for value in ("", "bypass", "../primary", "a b", "x" * 65):
            with self.subTest(value=value):
                with self.assertRaises(host.RequestError):
                    host.normalize_role(value)

    def test_origin_validation(self):
        host.validate_origin(["native-host", host.ALLOWED_ORIGIN])
        host.validate_origin(["native-host", host.ALLOWED_ORIGIN.rstrip("/")])
        with self.assertRaises(host.RequestError):
            host.validate_origin(["native-host", "chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/"])

    def test_message_framing(self):
        outgoing = io.BytesIO()
        host.write_message(outgoing, {"ok": True, "message": "готово"})
        outgoing.seek(0)
        decoded = host.read_message(outgoing)
        self.assertEqual(decoded, {"ok": True, "message": "готово"})

    def test_domain_list_parser_sorts_deduplicates_and_ignores_comments(self):
        self.assertEqual(
            host.parse_domain_list("# comment\nz.example.com\n\nA.example.com\na.example.com\n"),
            ["a.example.com", "z.example.com"],
        )

    def test_domain_list_parser_rejects_unexpected_output(self):
        with self.assertRaises(host.RequestError):
            host.parse_domain_list("== frankfurt ==\nexample.com\n")

    def test_apply_entry_change_preserves_comments(self):
        content = "# keep me\nalpha.example.com\nbeta.example.com\n"
        self.assertEqual(
            host.apply_entry_change(content, "add", "gamma.example.com"),
            "# keep me\nalpha.example.com\nbeta.example.com\ngamma.example.com\n",
        )
        self.assertEqual(
            host.apply_entry_change(content, "remove", "alpha.example.com"),
            "# keep me\nbeta.example.com\n",
        )
        with self.assertRaises(host.RequestError):
            host.apply_entry_change(content, "remove", "missing.example.com")

    @mock.patch.object(host, "core_request")
    def test_list_domains_reads_roles_from_core(self, core_request):
        core_request.return_value = {
            "ok": True,
            "lists": {"frankfurt": "chatgpt.com\n", "munich": "example.org\n"},
            "snapshot": {"roles": [{"id": "frankfurt", "state": "Ready"}]},
        }

        result = host.process_message({"action": "list-domains"})

        self.assertEqual(
            result["roles"],
            [
                {"name": "frankfurt", "state": "Ready", "domains": ["chatgpt.com"], "count": 1},
                {"name": "munich", "state": "", "domains": ["example.org"], "count": 1},
            ],
        )
        self.assertEqual(result["zones"]["frankfurt"], ["chatgpt.com"])
        self.assertEqual(result["counts"], {"frankfurt": 1, "munich": 1})
        core_request.assert_called_once_with("GetRoutingLists")

    @mock.patch.object(host, "core_request")
    def test_add_domain_saves_whole_role_list(self, core_request):
        core_request.side_effect = [
            {"ok": True, "lists": {"frankfurt": "chatgpt.com\n"}},
            {"ok": True, "message": "frankfurt list saved; Leshy restarted"},
        ]

        result = host.process_message({
            "action": "add-domain",
            "domain": "example.com",
            "zone": "frankfurt",
        })

        self.assertTrue(result["ok"])
        self.assertEqual(result["zone"], "frankfurt")
        self.assertEqual(result["domain"], "example.com")
        self.assertEqual(
            core_request.call_args_list[1],
            mock.call("SetRoutingList", {"list": "frankfurt", "content": "chatgpt.com\nexample.com\n"}),
        )

    @mock.patch.object(host, "core_request")
    def test_add_existing_domain_does_not_mutate(self, core_request):
        core_request.return_value = {"ok": True, "lists": {"frankfurt": "chatgpt.com\n"}}

        result = host.process_message({
            "action": "add-domain",
            "domain": "chatgpt.com",
            "zone": "frankfurt",
        })

        self.assertTrue(result["ok"])
        self.assertIn("already exists", result["message"])
        core_request.assert_called_once_with("GetRoutingLists")

    @mock.patch.object(host, "core_request")
    def test_remove_domain_removes_only_that_entry(self, core_request):
        core_request.side_effect = [
            {"ok": True, "lists": {"frankfurt": "# comment\nalpha.example.com\nbeta.example.com\n"}},
            {"ok": True},
        ]

        result = host.process_message({
            "action": "remove-domain",
            "domain": "alpha.example.com",
            "zone": "frankfurt",
        })

        self.assertTrue(result["ok"])
        self.assertEqual(
            core_request.call_args_list[1],
            mock.call("SetRoutingList", {"list": "frankfurt", "content": "# comment\nbeta.example.com\n"}),
        )

    @mock.patch.object(host, "core_request")
    def test_unknown_role_is_rejected_without_mutation(self, core_request):
        core_request.return_value = {"ok": True, "lists": {"frankfurt": ""}}

        with self.assertRaises(host.RequestError):
            host.process_message({"action": "add-domain", "domain": "example.com", "zone": "munich"})
        core_request.assert_called_once_with("GetRoutingLists")

    @mock.patch.object(host, "core_request")
    def test_core_error_is_surfaced(self, core_request):
        core_request.return_value = {"ok": True, "lists": {"frankfurt": "chatgpt.com\n"}}
        with self.assertRaises(host.RequestError):
            host.process_message({"action": "remove-domain", "domain": "other.com", "zone": "frankfurt"})

        core_request.return_value = {"ok": False, "error": "lifecycle transition in progress"}
        with self.assertRaises(host.RequestError) as context:
            host.process_message({"action": "list-domains"})
        self.assertIn("lifecycle transition in progress", str(context.exception))

    def test_ping_does_not_touch_core(self):
        result = host.process_message({"action": "ping"})
        self.assertEqual(result["extension_id"], host.EXTENSION_ID)

    @unittest.skipUnless(hasattr(socket, "AF_UNIX"), "AF_UNIX sockets are unavailable")
    def test_core_request_round_trip_over_unix_socket(self):
        with tempfile.TemporaryDirectory() as directory:
            socket_path = str(pathlib.Path(directory) / "core.sock")
            server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
            server.bind(socket_path)
            server.listen(1)
            received: list[dict] = []

            def serve():
                connection, _ = server.accept()
                with connection:
                    (length,) = struct.unpack(">I", connection.recv(4))
                    request = json.loads(connection.recv(length).decode("utf-8"))
                    received.append(request)
                    body = json.dumps({"ok": True, "lists": {"frankfurt": "chatgpt.com\n"}}).encode()
                    connection.sendall(struct.pack(">I", len(body)) + body)

            thread = threading.Thread(target=serve, daemon=True)
            thread.start()
            try:
                with mock.patch.dict(host.os.environ, {host.CORE_SOCKET_ENV: socket_path}):
                    result = host.process_message({"action": "list-domains"})
            finally:
                thread.join(timeout=5)
                server.close()

            self.assertEqual(received[0]["version"], host.API_VERSION)
            self.assertEqual(received[0]["method"], "GetRoutingLists")
            self.assertEqual(result["counts"], {"frankfurt": 1})


if __name__ == "__main__":
    unittest.main()
