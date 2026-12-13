#!/usr/bin/env python3
import importlib.util
import io
import os
from pathlib import Path
import sys
import unittest
from unittest import mock

MODULE_PATH = Path(__file__).with_name("vm.py")
SPEC = importlib.util.spec_from_file_location("kikimora_lab_vm", MODULE_PATH)
vm = importlib.util.module_from_spec(SPEC)
sys.modules[SPEC.name] = vm
assert SPEC.loader is not None
SPEC.loader.exec_module(vm)


class GuestPropertyParsingTest(unittest.TestCase):
    def test_prefers_requested_lan_adapter(self):
        text = """
/VirtualBox/GuestInfo/Net/0/V4/IP = '10.8.1.3'
/VirtualBox/GuestInfo/Net/1/V4/IP = '192.168.3.72'
/VirtualBox/GuestInfo/Net/2/V4/IP = '172.17.0.1'
"""
        self.assertEqual(vm.parse_guest_ipv4(text, 1), "192.168.3.72")

    def test_rejects_non_lab_addresses(self):
        text = """
/VirtualBox/GuestInfo/Net/0/V4/IP = '10.8.1.3'
/VirtualBox/GuestInfo/Net/1/V4/IP = '192.0.2.1'
"""
        self.assertIsNone(vm.parse_guest_ipv4(text, 0))


class HostResolutionTest(unittest.TestCase):
    def test_explicit_host_wins(self):
        target = vm.TARGETS["ubuntu"]
        with mock.patch.dict(os.environ, {target.host_env: "192.168.3.99"}):
            with mock.patch.object(vm, "discover_vbox_host", return_value="192.168.3.98"):
                self.assertEqual(
                    vm.resolve_host(target, "192.168.3.97"),
                    ("192.168.3.97", "--host"),
                )

    def test_environment_wins_over_vbox(self):
        target = vm.TARGETS["ubuntu"]
        with mock.patch.dict(os.environ, {target.host_env: "192.168.3.99"}):
            with mock.patch.object(vm, "discover_vbox_host", return_value="192.168.3.98"):
                self.assertEqual(
                    vm.resolve_host(target, None),
                    ("192.168.3.99", target.host_env),
                )

    def test_vbox_wins_over_fallback(self):
        target = vm.TARGETS["windows"]
        with mock.patch.dict(os.environ, {}, clear=False):
            with mock.patch.object(vm, "discover_vbox_host", return_value="192.168.3.73"):
                self.assertEqual(
                    vm.resolve_host(target, None),
                    ("192.168.3.73", "VirtualBox guest property"),
                )

    def test_documented_fallbacks(self):
        with mock.patch.object(vm, "discover_vbox_host", return_value=None):
            with mock.patch.dict(
                os.environ,
                {
                    "KIKIMORA_UBUNTU_VM_HOST": "",
                    "KIKIMORA_WINDOWS_VM_HOST": "",
                },
            ):
                self.assertEqual(
                    vm.resolve_host(vm.TARGETS["ubuntu"], None),
                    ("192.168.1.51", "documented fallback"),
                )
                self.assertEqual(
                    vm.resolve_host(vm.TARGETS["windows"], None),
                    ("192.168.3.72", "documented fallback"),
                )


class SSHConnectionTest(unittest.TestCase):
    def test_banner_timeout_follows_command_timeout_and_transport_error_is_not_auth(self):
        class FakeParamiko:
            class AuthenticationException(Exception):
                pass

            class AutoAddPolicy:
                pass

            class Client:
                def __init__(self):
                    self.calls = []
                    self.closed = False

                def load_system_host_keys(self):
                    pass

                def set_missing_host_key_policy(self, _policy):
                    pass

                def connect(self, **kwargs):
                    self.calls.append(kwargs)
                    raise RuntimeError("Error reading SSH protocol banner")

                def close(self):
                    self.closed = True

            def __init__(self):
                self.clients = []

            def SSHClient(self):
                client = self.Client()
                self.clients.append(client)
                return client

        fake = FakeParamiko()
        with mock.patch.object(vm, "_load_paramiko", return_value=fake):
            with mock.patch.dict(os.environ, {"LAB_PW": "test-only-password"}):
                with self.assertRaisesRegex(
                    RuntimeError,
                    "SSH transport or protocol handshake failed before authentication: Error reading SSH protocol banner",
                ):
                    vm.connect_ssh("192.168.1.51", "greymouse", 120, None)

        self.assertEqual(len(fake.clients), 1)
        self.assertEqual(fake.clients[0].calls[0]["timeout"], 30)
        self.assertEqual(fake.clients[0].calls[0]["banner_timeout"], 30)
        self.assertTrue(fake.clients[0].closed)

    def test_password_fallback_runs_only_after_key_authentication_rejection(self):
        class FakeParamiko:
            class AuthenticationException(Exception):
                pass

            class AutoAddPolicy:
                pass

            class Client:
                def __init__(self, fail):
                    self.fail = fail
                    self.calls = []

                def load_system_host_keys(self):
                    pass

                def set_missing_host_key_policy(self, _policy):
                    pass

                def connect(self, **kwargs):
                    self.calls.append(kwargs)
                    if self.fail:
                        raise FakeParamiko.AuthenticationException("key refused")

                def close(self):
                    pass

            def __init__(self):
                self.clients = []

            def SSHClient(self):
                client = self.Client(fail=not self.clients)
                self.clients.append(client)
                return client

        fake = FakeParamiko()
        with mock.patch.object(vm, "_load_paramiko", return_value=fake):
            with mock.patch.dict(os.environ, {"LAB_PW": "test-only-password"}):
                self.assertIs(
                    vm.connect_ssh("192.168.1.51", "greymouse", 120, None),
                    fake.clients[1],
                )

        self.assertEqual(len(fake.clients), 2)
        self.assertIn("password", fake.clients[1].calls[0])


class ConsoleOutputTest(unittest.TestCase):
    def test_remote_unicode_is_escaped_for_a_limited_console_encoding(self):
        sink = io.BytesIO()
        stream = io.TextIOWrapper(sink, encoding="cp1251", newline="\n")
        vm.configure_console_output(stdout=stream, stderr=io.StringIO())
        print("●", file=stream)
        stream.flush()
        self.assertEqual(sink.getvalue(), b"\\u25cf\n")


if __name__ == "__main__":
    unittest.main()
