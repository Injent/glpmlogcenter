import io
import json
from pathlib import Path
import tempfile
import subprocess
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import install
import server
import update_healthcheck

TARGET = server.IMAGE + "@sha256:" + "a" * 64
PREVIOUS = server.IMAGE + "@sha256:" + "b" * 64


KEYS = {"APP_SIGNING_KEY": "s" * 40, "OPERATOR_KEYS": {"operator": "o" * 40},
        "CI_KEYS": {"mobile": "c" * 40}}
AUTH = {"username": "ci", "token": "x" * 40, "credentials": json.dumps(KEYS, indent=2)}


class InstallerExecutionTests(unittest.TestCase):
    def test_target_user_does_not_inherit_the_administrators_working_directory(self):
        user = SimpleNamespace(pw_name="glpm_workspace", pw_dir="/home/glpm_workspace")
        result = subprocess.CompletedProcess([], 0, stdout="ok", stderr="")
        with patch.object(install.subprocess, "run", return_value=result) as process:
            self.assertEqual("ok", install.as_user(user, ["/usr/bin/podman", "info"], {"PATH": "/usr/bin:/bin"}))
        args, kwargs = process.call_args
        self.assertEqual("/usr/sbin/runuser", args[0][0])
        self.assertEqual(user.pw_dir, kwargs["cwd"])

    def test_failed_step_shows_the_command_and_error_but_masks_credentials(self):
        password = "secret-database-password"
        token = "secret-operator-token"
        result = subprocess.CompletedProcess([], 125, stdout="", stderr=f"cannot chdir; {password}; {token}; postgresql://user:other-password@localhost/db")
        with patch.object(install, "SECRET_VALUES", (password, token)), \
             patch.object(install.subprocess, "run", return_value=result), self.assertRaises(RuntimeError) as caught:
            install.run(["/usr/sbin/runuser", "-u", "glpm_workspace", "--", "/usr/bin/podman", "info"])
        message = str(caught.exception)
        self.assertIn("podman info", message)
        self.assertIn("cannot chdir", message)
        for secret in (password, token, "other-password"):
            self.assertNotIn(secret, message)


class CommandBoundaryTests(unittest.TestCase):
    def test_health_accepts_the_applications_204_and_other_success_statuses(self):
        for status in (200, 201, 204, 299, 300, 503):
            response = SimpleNamespace(status=status)
            context = unittest.mock.MagicMock()
            context.__enter__.return_value = response
            opener = SimpleNamespace(open=lambda *args, **kwargs: context)
            with self.subTest(status=status), patch.object(server.urllib.request, "build_opener", return_value=opener):
                self.assertEqual(200 <= status < 300, server.health(8080))

    def test_health_patch_preserves_all_other_installed_code(self):
        current = Path(server.__file__).read_bytes()
        before = current.replace(update_healthcheck.NEW.encode(), update_healthcheck.OLD.encode())
        # The updater accepts only the original, pinned pre-migration helper.
        import hashlib
        with patch.object(update_healthcheck, "OLD_SHA256", hashlib.sha256(before).hexdigest()):
            self.assertEqual(current, update_healthcheck.patched(before))
        with self.assertRaises(RuntimeError):
            update_healthcheck.patched(before + b"\n# unexpected modification\n")

    def test_only_status_or_exact_pinned_repository(self):
        self.assertIsNone(server.ssh_command("status"))
        self.assertEqual(TARGET, server.ssh_command("deploy " + TARGET))
        for value in ("", "bash -s", "id", "sftp", "scp -t /tmp", "status; id", "deploy latest",
                      "deploy " + TARGET + "; id", "deploy " + TARGET + "\n", "deploy " + TARGET + " extra",
                      "deploy " + TARGET.replace("injent", "attacker"), "deploy " + TARGET.upper()):
            with self.subTest(value=value), self.assertRaises(ValueError):
                server.ssh_command(value)

    def test_bounded_credentials_and_no_script_input(self):
        value = AUTH
        self.assertEqual(value, server.credentials(io.StringIO(json.dumps(value))))
        for bad in ("x" * 110001, '"string"', '{"username":"a","token":"short"}',
                    '{"username":"a; id","token":"' + "x" * 40 + '"}',
                    json.dumps(dict(value, command="bash"))):
            with self.subTest(bad=bad[:40]), self.assertRaises((ValueError, TypeError)):
                server.credentials(io.StringIO(bad))

    def test_invalid_key_bundle_is_rejected(self):
        for bad in [None, "{}", "invalid", json.dumps(dict(KEYS, DATABASE_URL="override")),
                    json.dumps(dict(KEYS, OPERATOR_KEYS={})), json.dumps(dict(KEYS, CI_KEYS={"ci": "s" * 40})),
                    json.dumps(dict(KEYS, APP_SIGNING_KEY="short")), json.dumps(dict(KEYS, CI_KEYS="wrong")),
                    json.dumps(KEYS)[:-1] + ', "CI_KEYS": {}}']:
            with self.assertRaises(ValueError):
                server.credentials(io.StringIO(json.dumps(dict(AUTH, credentials=bad))))

    def test_runtime_cannot_bind_publicly_mount_host_home_or_get_root(self):
        command = server.container_command(TARGET, 8080, "/home/glpm_workspace/.local/share/glpm-logcenter/data")
        for required in ("--cap-drop=ALL", "--security-opt=no-new-privileges", "--read-only",
                         "--publish=127.0.0.1:8080:8080", "--memory=768m", "--cpus=1", "--pids-limit=256",
                         "--user=10001:10001", "--network=slirp4netns:allow_host_loopback=false"):
            self.assertIn(required, command)
        self.assertNotIn("--privileged", command)
        mounts = [part for part in command if part.startswith("--volume=")]
        self.assertEqual(2, len(mounts))
        self.assertIn("--volume=/var/run/postgresql:/var/run/postgresql:ro", mounts)
        self.assertEqual(TARGET, command[-1])
        with self.assertRaises(ValueError):
            server.container_command(TARGET, 22, "/data")

    def test_state_rejects_another_image(self):
        with tempfile.TemporaryDirectory() as temporary:
            path = Path(temporary) / "current.json"
            server.state_write(path, TARGET)
            self.assertEqual({"image": TARGET}, server.state_read(path))
            self.assertEqual(0o600, path.stat().st_mode & 0o777)
            path.write_text('{"image":"ubuntu:latest"}')
            with self.assertRaises(ValueError):
                server.state_read(path)

    def test_backup_uses_only_the_isolated_database_without_password_in_argv(self):
        url = "postgresql://glpm_workspace:" + "x" * 40 + "@localhost/glpm_workspace?host=/var/run/postgresql&sslmode=disable"
        env = server.backup_environment(url, {"PATH": "/usr/bin:/bin"})
        self.assertEqual("glpm_workspace", env["PGDATABASE"])
        self.assertEqual("/var/run/postgresql", env["PGHOST"])
        self.assertEqual("x" * 40, env["PGPASSWORD"])
        for bad in (url.replace("/glpm_workspace?", "/glpm?"), url.replace("localhost", "remote.example")):
            with self.assertRaises(ValueError):
                server.backup_environment(bad, {})


class DeploymentRecoveryTests(unittest.TestCase):
    def attempt(self, previous, failures):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        state = Path(temporary.name)
        if previous:
            server.state_write(state / "current.json", previous, json.dumps(dict(KEYS, APP_SIGNING_KEY="p" * 40)))
        calls = []

        def fake_run(args, env, **kwargs):
            calls.append(args)
            if "pull" in args:
                authfile = Path(args[args.index("--authfile") + 1])
                self.assertEqual(0o600, authfile.stat().st_mode & 0o777)
                self.assertEqual({"ghcr.io"}, set(json.loads(authfile.read_text())["auths"]))

        with patch.object(server, "run", side_effect=fake_run), \
             patch.object(server, "backup_database") as backup, \
             patch.object(server, "wait_healthy", side_effect=failures), \
             patch("builtins.print"):
            try:
                server.deploy(TARGET, AUTH, {"port": 8080}, state,
                              {"XDG_RUNTIME_DIR": str(state)})
            except RuntimeError as error:
                result = str(error)
            else:
                result = "success"
            backup.assert_called_once()
        self.assertFalse(list(state.glob("glpm-registry-*")), "Registry token must be deleted")
        release = server.state_read(state / "current.json")
        if release:
            self.assertEqual({"image", "credentials"}, set(release))
            expected = KEYS if result == "success" else dict(KEYS, APP_SIGNING_KEY="p" * 40)
            self.assertEqual(expected, json.loads(release["credentials"]))
        return result, release["image"] if release else None, calls

    def test_success_commits_exact_digest(self):
        result, current, calls = self.attempt(PREVIOUS, [None])
        self.assertEqual(("success", TARGET), (result, current))
        self.assertEqual("pull", calls[0][1])

    def test_unhealthy_upgrade_restores_previous_image(self):
        result, current, calls = self.attempt(PREVIOUS, [RuntimeError("bad health"), None])
        self.assertEqual(PREVIOUS, current)
        self.assertIn("previous image was restored", result)
        self.assertEqual(2, sum("start" in call for call in calls))

    def test_unhealthy_first_install_stays_stopped(self):
        result, current, calls = self.attempt(None, [RuntimeError("bad health")])
        self.assertIsNone(current)
        self.assertIn("service is stopped", result)
        self.assertEqual(2, sum("stop" in call for call in calls))

    def test_failed_pull_does_not_stop_existing_service(self):
        with tempfile.TemporaryDirectory() as temporary:
            state = Path(temporary)
            server.state_write(state / "current.json", PREVIOUS)
            with patch.object(server, "run", side_effect=RuntimeError("pull failed")) as call, \
                 patch.object(server, "backup_database") as backup:
                with self.assertRaises(RuntimeError):
                    server.deploy(TARGET, AUTH, {}, state,
                                  {"XDG_RUNTIME_DIR": str(state)})
                self.assertEqual(1, call.call_count)
                backup.assert_not_called()
            self.assertEqual({"image": PREVIOUS}, server.state_read(state / "current.json"))


@unittest.skipUnless(Path("/usr/sbin/sshd").exists() and Path("/run/sshd").exists(), "sshd parser not installed")
class OpenSSHConfigurationTests(unittest.TestCase):
    def test_existing_admin_and_database_forwarding_are_preserved(self):
        # On the GLPM host, validate its real drop-in without changing sshd.
        original = Path("/etc/ssh/sshd_config.d/60-glpm-workspace.conf")
        old = original.read_text() if original.exists() else '''Match User glpm_workspace
    AllowUsers glpm_workspace
    AuthenticationMethods publickey
    PasswordAuthentication no
    KbdInteractiveAuthentication no
    AllowTcpForwarding local
    PermitOpen 127.0.0.1:5432
    PermitListen none
    PermitTTY no
    MaxSessions 0
    ForceCommand /usr/sbin/nologin
Match all
'''
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            key = directory / "host_key"
            subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", str(key)], check=True, capture_output=True)
            basic = f"HostKey {key}\nPort 22222\n"
            before, after = directory / "before", directory / "after"
            before.write_text(basic + old + "AllowUsers rcfhrz\n")
            after.write_text(basic + install.updated_ssh(old) + "AllowUsers rcfhrz\n")

            def effective(path, user):
                result = subprocess.run(["/usr/sbin/sshd", "-T", "-f", str(path), "-C",
                                         f"user={user},addr=127.0.0.1,host=localhost"],
                                        text=True, capture_output=True)
                self.assertEqual(0, result.returncode, result.stderr)
                values = {}
                for line in result.stdout.splitlines():
                    name, value = line.split(" ", 1)
                    values[name] = (values.get(name, "") + " " + value).strip()
                return values

            for user in ("rcfhrz", "unlisted_probe"):
                self.assertEqual(effective(before, user), effective(after, user))
            options = effective(after, "glpm_workspace")
            for name, value in {"forcecommand": "none", "maxsessions": "1", "passwordauthentication": "no",
                    "permittty": "no", "allowtcpforwarding": "local", "permitopen": "127.0.0.1:5432",
                    "permitlisten": "none", "permituserenvironment": "no",
                    "authorizedkeysfile": "/etc/ssh/authorized_keys/glpm_workspace"}.items():
                self.assertEqual(value, options[name], name)


if __name__ == "__main__":
    unittest.main()
