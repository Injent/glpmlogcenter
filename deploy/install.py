#!/usr/bin/python3
"""One-time sudo installation on the existing Ubuntu GLPM host. No application is started."""
import fnmatch
import json
import os
from pathlib import Path
import pwd
import re
import shutil
import socket
import subprocess
import sys
import time
from urllib.parse import quote

ACCOUNT = "glpm_workspace"
SSH = Path("/etc/ssh/sshd_config.d/60-glpm-workspace.conf")
KEYS = Path("/etc/ssh/authorized_keys/glpm_workspace")
ROOT_CONFIG = Path("/etc/glpm-logcenter")
HELPER = Path("/usr/local/libexec/glpm-logcenter.py")
UNIT = Path("/etc/systemd/user/glpm-logcenter.service")
SECRET_VALUES = ()


def redact(value):
    for secret in SECRET_VALUES:
        value = value.replace(secret, "<redacted>")
    return re.sub(r"(postgres(?:ql)?://[^:\s]+:)[^@\s]+@", r"\1<redacted>@", value)


def run(args, **kwargs):
    result = subprocess.run(args, text=True, capture_output=True, **kwargs)
    if result.returncode:
        details = redact((result.stderr or result.stdout).strip())[-2000:]
        command = redact(" ".join(str(arg) for arg in args))
        raise RuntimeError(f"{command} failed (exit {result.returncode})" + (": " + details if details else ""))
    return result.stdout.strip()


def as_user(user, command, env, timeout=60):
    # Podman re-execs inside a user namespace and must be able to enter cwd.
    # runuser alone inherits the administrator's inaccessible working directory.
    return run(["/usr/sbin/runuser", "-u", user.pw_name, "--", *command],
               env=env, cwd=user.pw_dir, timeout=timeout)


def options(context):
    result = {}
    for line in run(["/usr/sbin/sshd", "-T", "-C", context]).splitlines():
        key, value = line.split(" ", 1)
        result[key] = (result.get(key, "") + " " + value).strip()
    return result


def write(path, content, mode, uid=0, gid=0):
    path.write_text(content)
    path.chmod(mode)
    os.chown(path, uid, gid)


def updated_ssh(old_ssh):
    new_ssh = old_ssh.replace("MaxSessions 0", "MaxSessions 1").replace("ForceCommand /usr/sbin/nologin", "ForceCommand none")
    return new_ssh.replace("Match all", "    AuthorizedKeysFile /etc/ssh/authorized_keys/glpm_workspace\nMatch all")


def install(payload_path):
    global SECRET_VALUES
    if os.geteuid() != 0:
        raise RuntimeError("Run this installer with sudo")
    os.umask(0o077)
    payload = json.loads(payload_path.read_text())
    SECRET_VALUES = tuple(payload[field] for field in ("databasePassword", "appSigningKey", "operatorToken", "ciToken")
                          if isinstance(payload.get(field), str) and payload[field])
    for field in ("databasePassword", "appSigningKey", "operatorToken", "ciToken"):
        if not re.fullmatch(r"[A-Za-z0-9_-]{40,100}", payload[field]):
            raise ValueError(f"Invalid {field}")
    public = payload["deployPublicKey"].strip()
    if not re.fullmatch(r"ssh-ed25519 [A-Za-z0-9+/=]+(?: [^\r\n]+)?", public):
        raise ValueError("Invalid deployment public key")
    if len({payload[k] for k in ("appSigningKey", "operatorToken", "ciToken", "databasePassword")}) != 4:
        raise ValueError("Use different keys for each purpose")
    user = pwd.getpwnam(ACCOUNT)
    home = Path(user.pw_dir)
    if set(run(["id", "-nG", ACCOUNT]).split()) != {ACCOUNT}:
        raise RuntimeError("Unexpected user groups; inspect before installing")
    if not SSH.is_file() or ROOT_CONFIG.exists() or KEYS.exists() or HELPER.exists() or UNIT.exists():
        raise RuntimeError("Unexpected or already installed configuration; refusing to overwrite")
    source = Path(__file__).resolve().parent
    old_ssh = SSH.read_text()
    if "MaxSessions 0" not in old_ssh or "ForceCommand /usr/sbin/nologin" not in old_ssh:
        raise RuntimeError("Expected the previously configured tunnel-only account")
    old_key = (home / ".ssh/authorized_keys").read_text().strip()
    found = re.findall(r"ssh-ed25519 [A-Za-z0-9+/=]+(?: [^\r\n]+)?", old_key)
    if len(found) != 1 or found[0].split()[1] == public.split()[1]:
        raise RuntimeError("Expected one existing tunnel key and a different deployment key")
    with socket.socket() as probe:
        probe.bind(("127.0.0.1", 8080))
    database_url = ("postgresql://glpm_workspace:" + quote(payload["databasePassword"], safe="")
                    + "@localhost/glpm_workspace?host=/var/run/postgresql&sslmode=disable")
    test_env = dict(os.environ, PGPASSWORD=payload["databasePassword"], PGCONNECT_TIMEOUT="5")
    psql = ["/usr/bin/psql", "-XAt", "-h", "/var/run/postgresql", "-U", ACCOUNT]
    if as_user(user, psql + ["-d", ACCOUNT, "-c", "SELECT current_database() || ':' || current_user"], test_env) != ACCOUNT + ":" + ACCOUNT:
        raise RuntimeError("The isolated PostgreSQL database is not accessible")
    privileged = as_user(user, psql + ["-d", ACCOUNT, "-c", "SELECT rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls FROM pg_roles WHERE rolname=current_user"], test_env)
    memberships = as_user(user, psql + ["-d", ACCOUNT, "-c", "SELECT count(*) FROM pg_auth_members WHERE member=(SELECT oid FROM pg_roles WHERE rolname=current_user)"], test_env)
    if privileged != "f" or memberships != "0":
        raise RuntimeError("The database role has unexpected elevated privileges")
    for forbidden in ("glpm", "postgres", "template1"):
        result = subprocess.run(["/usr/sbin/runuser", "-u", ACCOUNT, "--", *psql, "-d", forbidden, "-c", "SELECT 1"],
                                cwd=user.pw_dir, env=test_env, text=True, capture_output=True)
        if result.returncode == 0 or "pg_hba.conf rejects connection" not in result.stderr:
            raise RuntimeError("PostgreSQL must explicitly reject this role from database " + forbidden)
    # Do not change HBA, grants, application files, or the main PostgreSQL role.
    admin_before = options("user=rcfhrz,addr=127.0.0.1,host=localhost")
    backup = Path("/var/backups") / ("glpm-logcenter-" + time.strftime("%Y%m%d-%H%M%S"))
    backup.mkdir(mode=0o700)
    shutil.copy2(SSH, backup / SSH.name)
    (backup / "old-shell").write_text(user.pw_shell)
    (backup / "old-authorized_keys").write_text(old_key + "\n")
    linger_before = Path("/var/lib/systemd/linger") / ACCOUNT
    had_linger = linger_before.exists()
    slice_directory = Path(f"/etc/systemd/system.control/user-{user.pw_uid}.slice.d")
    if slice_directory.exists():
        raise RuntimeError("Existing account resource limits require a manual review before installation")
    state = home / ".local/share/glpm-logcenter"
    user_env = {"HOME": str(home), "USER": ACCOUNT, "LOGNAME": ACCOUNT, "PATH": "/usr/bin:/bin",
                "XDG_RUNTIME_DIR": f"/run/user/{user.pw_uid}",
                "DBUS_SESSION_BUS_ADDRESS": f"unix:path=/run/user/{user.pw_uid}/bus"}
    try:
        run(["/usr/bin/apt-get", "update", "-qq"], timeout=180)
        run(["/usr/bin/apt-get", "install", "-y", "--no-install-recommends", "podman", "uidmap", "slirp4netns",
             "fuse-overlayfs", "dbus-user-session"], env=dict(os.environ, DEBIAN_FRONTEND="noninteractive"), timeout=600)
        for path in ("/etc/subuid", "/etc/subgid"):
            if not any(line.startswith(ACCOUNT + ":") and int(line.split(":")[2]) >= 65536
                       for line in Path(path).read_text().splitlines() if line and not line.startswith("#")):
                raise RuntimeError("Missing subordinate UID/GID allocation")
        ROOT_CONFIG.mkdir(mode=0o750)
        ROOT_CONFIG.chmod(0o750)
        os.chown(ROOT_CONFIG, 0, user.pw_gid)
        config = {"port": 8080, "database_url": database_url}
        write(ROOT_CONFIG / "config.json", json.dumps(config), 0o640, gid=user.pw_gid)
        values = {"LISTEN_ADDR": "0.0.0.0:8080", "DATABASE_URL": database_url,
                  "APP_TOKEN_ISSUER": "glpm", "APP_SIGNING_KEY": payload["appSigningKey"],
                  "OPERATOR_KEYS": json.dumps({"misha": payload["operatorToken"]}, separators=(",", ":")),
                  "CI_KEYS": json.dumps({"glpm-mobile": payload["ciToken"]}, separators=(",", ":"))}
        write(ROOT_CONFIG / "app.env", "".join(k + "=" + v + "\n" for k, v in values.items()), 0o640, gid=user.pw_gid)
        HELPER.parent.mkdir(mode=0o755, exist_ok=True)
        HELPER.parent.chmod(0o755)
        write(HELPER, (source / "server.py").read_text(), 0o755)
        write(UNIT, (source / "glpm-logcenter.service").read_text(), 0o644)
        for directory in (home / ".local", home / ".local/share", state, state / "data", state / "backups"):
            directory.mkdir(mode=0o700, exist_ok=True)
            os.chown(directory, user.pw_uid, user.pw_gid)
        KEYS.parent.mkdir(mode=0o755, exist_ok=True)
        KEYS.parent.chmod(0o755)
        write(KEYS, 'restrict,port-forwarding,permitopen="127.0.0.1:5432",command="/usr/sbin/nologin" '
              + found[0] + '\nrestrict,command="/usr/bin/python3 -I /usr/local/libexec/glpm-logcenter.py ssh" '
              + public + "\n", 0o644)
        write(SSH, updated_ssh(old_ssh), 0o644)
        run(["/usr/sbin/usermod", "--shell", "/bin/sh", ACCOUNT])
        run(["/usr/sbin/sshd", "-t"])
        if options("user=rcfhrz,addr=127.0.0.1,host=localhost") != admin_before:
            raise RuntimeError("Administrator SSH settings changed")
        effective = options("user=glpm_workspace,addr=127.0.0.1,host=localhost")
        for key, expected in {"forcecommand": "none", "authorizedkeysfile": str(KEYS), "maxsessions": "1",
                "passwordauthentication": "no", "kbdinteractiveauthentication": "no", "permittty": "no",
                "allowtcpforwarding": "local", "permitopen": "127.0.0.1:5432", "permitlisten": "none",
                "allowagentforwarding": "no", "permituserrc": "no", "permituserenvironment": "no",
                "authorizedkeyscommand": "none"}.items():
            if effective.get(key) != expected:
                raise RuntimeError("Unexpected SSH setting: " + key)
        if not any(fnmatch.fnmatch(ACCOUNT, p) for p in effective.get("allowusers", "").split()):
            raise RuntimeError("AllowUsers excludes the account")
        run(["loginctl", "enable-linger", ACCOUNT])
        run(["systemctl", "start", f"user@{user.pw_uid}.service"])
        # A hard limit for the shared account includes builds, pulls, and app processes.
        run(["systemctl", "set-property", f"user-{user.pw_uid}.slice", "MemoryMax=1536M", "CPUQuota=100%", "TasksMax=512"])
        as_user(user, ["/usr/bin/systemctl", "--user", "daemon-reload"], user_env)
        as_user(user, ["/usr/bin/systemctl", "--user", "enable", "glpm-logcenter.service"], user_env)
        info = json.loads(as_user(user, ["/usr/bin/podman", "info", "--format", "json"], user_env, timeout=30))
        if not info["host"]["security"]["rootless"]:
            raise RuntimeError("Podman is not rootless")
        # Verify the actual runtime identity can read root-owned configuration and helper.
        status = json.loads(as_user(user, ["/usr/bin/python3", "-I", str(HELPER), "ssh"],
                                   dict(user_env, SSH_ORIGINAL_COMMAND="status"), timeout=10))
        if status["image"] is not None:
            raise RuntimeError("Unexpected existing deployment state")
        run(["systemctl", "reload", "ssh"])
        payload_path.unlink()
        print(json.dumps({"installed": True, "sshUser": ACCOUNT, "rootless": True,
                          "databaseTunnelPreserved": True, "applicationStarted": False,
                          "localHttp": "127.0.0.1:8080", "backup": str(backup)}))
    except Exception:
        # Restore SSH before reporting failure. Never leave a shell-enabled account.
        SSH.write_text(old_ssh)
        SSH.chmod(0o644)
        run(["/usr/sbin/usermod", "--shell", user.pw_shell, ACCOUNT])
        run(["/usr/sbin/sshd", "-t"])
        run(["systemctl", "reload", "ssh"])
        if not had_linger:
            subprocess.run(["loginctl", "disable-linger", ACCOUNT], capture_output=True)
        if slice_directory.exists():
            shutil.rmtree(slice_directory)
            subprocess.run(["systemctl", "daemon-reload"], capture_output=True)
        (home / ".config/systemd/user/default.target.wants/glpm-logcenter.service").unlink(missing_ok=True)
        for path in (KEYS, HELPER, UNIT):
            path.unlink(missing_ok=True)
        if ROOT_CONFIG.exists():
            shutil.rmtree(ROOT_CONFIG)
        raise


if __name__ == "__main__":
    try:
        install(Path(sys.argv[1]).resolve())
    except Exception as error:
        detail = str(error) if isinstance(error, (ValueError, RuntimeError)) else type(error).__name__
        if isinstance(error, OSError) and error.filename:
            detail += ": " + error.filename
        print("Installation stopped: " + detail, file=sys.stderr)
        sys.exit(1)
