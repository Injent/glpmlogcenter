#!/usr/bin/python3
"""Root-owned, unprivileged entry point. Never executes commands from the repository."""
import base64
import fcntl
import json
import os
from pathlib import Path
import pwd
import re
import signal
import subprocess
import sys
import tempfile
import time
import urllib.request
from urllib.parse import parse_qs, unquote, urlsplit

ACCOUNT = "glpm_workspace"
IMAGE = "ghcr.io/injent/glpmlogcenter"
CONFIG = Path("/etc/glpm-logcenter/config.json")
ENV_FILE = "/etc/glpm-logcenter/app.env"
SERVICE = "glpm-logcenter.service"
IMAGE_RE = re.compile(re.escape(IMAGE) + r"@sha256:[0-9a-f]{64}")


def image(value):
    if not isinstance(value, str) or not IMAGE_RE.fullmatch(value):
        raise ValueError("Only the LogCenter image pinned by SHA256 is allowed")
    return value


def ssh_command(value):
    if value == "status":
        return None
    if not value.startswith("deploy "):
        raise ValueError("Allowed commands: status, deploy <image@sha256:digest>")
    return image(value[len("deploy "):])


def unique_fields(pairs):
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ValueError("Duplicate JSON field")
    return result


def validate_credentials(raw):
    if not isinstance(raw, str) or len(raw.encode()) > 49152:
        raise ValueError("Invalid LOGCENTER_CREDENTIALS size")
    values = json.loads(raw, object_pairs_hook=unique_fields)
    if not isinstance(values, dict) or set(values) != {"APP_SIGNING_KEY", "OPERATOR_KEYS", "CI_KEYS"}:
        raise ValueError("Invalid LOGCENTER_CREDENTIALS fields")
    signing = values["APP_SIGNING_KEY"]
    if not isinstance(signing, str) or len(signing.encode()) < 32 or "\x00" in signing:
        raise ValueError("Invalid APP_SIGNING_KEY")
    seen = {signing}
    for group in ("OPERATOR_KEYS", "CI_KEYS"):
        keys = values[group]
        if not isinstance(keys, dict) or not keys:
            raise ValueError(f"Expected a nonempty object for {group}")
        for name, token in keys.items():
            if not name.strip() or len(name.encode()) > 128 or "\x00" in name:
                raise ValueError(f"Invalid name in {group}")
            if (not isinstance(token, str) or len(token.encode()) < 32 or token in seen
                    or any(c in token for c in " \t\r\n\x00")):
                raise ValueError(f"Invalid or reused token in {group}")
            seen.add(token)


def credentials(stream):
    # Allow for JSON escaping of the 48 KiB secret plus the short-lived registry token.
    raw = stream.read(110001)
    if len(raw) > 110000:
        raise ValueError("Deployment input is too large")
    data = json.loads(raw, object_pairs_hook=unique_fields)
    if not isinstance(data, dict) or set(data) != {"username", "token", "credentials"}:
        raise ValueError("Expected registry login and LOGCENTER_CREDENTIALS")
    validate_credentials(data["credentials"])
    if not isinstance(data["username"], str) or not re.fullmatch(r"[A-Za-z0-9_-]{1,100}", data["username"]):
        raise ValueError("Invalid registry username")
    if not isinstance(data["token"], str) or not re.fullmatch(r"[A-Za-z0-9_.-]{20,8192}", data["token"]):
        raise ValueError("Invalid registry token")
    return data


def environment(user):
    return {"HOME": user.pw_dir, "USER": ACCOUNT, "LOGNAME": ACCOUNT,
            "PATH": "/usr/bin:/bin", "LANG": "C.UTF-8",
            "XDG_RUNTIME_DIR": f"/run/user/{user.pw_uid}",
            "DBUS_SESSION_BUS_ADDRESS": f"unix:path=/run/user/{user.pw_uid}/bus"}


def run(args, env, timeout=60, **kwargs):
    # Do not echo stderr: it can contain a database connection string.
    result = subprocess.run(args, env=env, capture_output=True, timeout=timeout, **kwargs)
    if result.returncode:
        raise RuntimeError(f"{Path(args[0]).name} failed (exit {result.returncode}); see the server journal")
    return result


def state_write(path, value, credentials_json=None):
    release = {"image": image(value)}
    if credentials_json is not None:
        release["credentials"] = credentials_json
    fd, temporary = tempfile.mkstemp(prefix=".current-", dir=path.parent)
    try:
        with os.fdopen(fd, "w") as stream:
            json.dump(release, stream, ensure_ascii=False)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, path)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


def state_read(path):
    if not path.exists():
        return None
    release = json.loads(path.read_text())
    image(release["image"])
    if "credentials" in release:
        validate_credentials(release["credentials"])
    return release


def health(port):
    try:
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        with opener.open(f"http://127.0.0.1:{port}/healthz", timeout=3) as response:
            return 200 <= response.status < 300
    except (OSError, urllib.error.URLError):
        return False


def wait_healthy(env, port, expected):
    for _ in range(45):
        # Check the specific container, not just another service on the port.
        result = subprocess.run(["/usr/bin/podman", "inspect", "--format", "{{.State.Running}} {{.ImageName}}", "glpm-logcenter"],
                                env=env, capture_output=True, text=True, timeout=10)
        if result.returncode == 0 and result.stdout.strip() == f"true {expected}" and health(port):
            return
        time.sleep(2)
    raise RuntimeError("The new LogCenter version did not become healthy")


def backup_database(config, state, env):
    directory = state / "backups"
    directory.mkdir(mode=0o700, exist_ok=True)
    destination = directory / (time.strftime("%Y%m%d-%H%M%S") + ".dump")
    try:
        run(["/usr/bin/pg_dump", "--format=custom", "--file", str(destination)],
            backup_environment(config["database_url"], env), timeout=120)
    except Exception:
        destination.unlink(missing_ok=True)
        raise
    for old in sorted(directory.glob("*.dump"))[:-3]:
        old.unlink()


def backup_environment(database_url, env):
    # libpq does not consistently expand a URI received through PGDATABASE.
    # Keep the password out of argv and explicitly use the isolated local DB.
    parsed = urlsplit(database_url)
    query = parse_qs(parsed.query)
    if (parsed.scheme not in ("postgres", "postgresql") or parsed.username != ACCOUNT
            or parsed.path != "/" + ACCOUNT or parsed.hostname != "localhost"
            or query.get("host") != ["/var/run/postgresql"] or not parsed.password):
        raise ValueError("Backup must use the isolated local database")
    return dict(env, PGDATABASE=ACCOUNT, PGUSER=ACCOUNT, PGHOST="/var/run/postgresql", PGPORT="5432",
                PGPASSWORD=unquote(parsed.password), PGSSLMODE="disable", PGCONNECT_TIMEOUT="10")


def deploy(target, auth, config, state, env):
    image(target)
    with (state / "deploy.lock").open("a") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise RuntimeError("Another deployment is in progress") from None
        current = state / "current.json"
        previous = state_read(current)
        # Registry token exists only during pull. No persistent login or PAT.
        with tempfile.TemporaryDirectory(prefix="glpm-registry-", dir=env["XDG_RUNTIME_DIR"]) as directory:
            authfile = Path(directory) / "auth.json"
            encoded = base64.b64encode((auth["username"] + ":" + auth["token"]).encode()).decode()
            authfile.write_text(json.dumps({"auths": {"ghcr.io": {"auth": encoded}}}))
            authfile.chmod(0o600)
            run(["/usr/bin/podman", "pull", "--authfile", str(authfile), target], env, timeout=240)
        backup_database(config, state, env)
        run(["/usr/bin/systemctl", "--user", "stop", SERVICE], env)
        try:
            state_write(current, target, auth["credentials"])
            run(["/usr/bin/systemctl", "--user", "reset-failed", SERVICE], env)
            run(["/usr/bin/systemctl", "--user", "start", SERVICE], env)
            wait_healthy(env, config["port"], target)
        except Exception:
            run(["/usr/bin/systemctl", "--user", "stop", SERVICE], env)
            if previous:
                state_write(current, previous["image"], previous.get("credentials"))
                run(["/usr/bin/systemctl", "--user", "reset-failed", SERVICE], env)
                run(["/usr/bin/systemctl", "--user", "start", SERVICE], env)
                wait_healthy(env, config["port"], previous["image"])
                raise RuntimeError("Deployment failed; the previous image was restored") from None
            current.unlink(missing_ok=True)
            raise RuntimeError("First deployment failed; the service is stopped") from None
        print(json.dumps({"deployed": target, "healthy": True}))


def container_command(target, port, data):
    image(target)
    if not isinstance(port, int) or not 1024 <= port <= 65535:
        raise ValueError("Invalid local port")
    return ["/usr/bin/podman", "run", "--rm", "--name=glpm-logcenter", "--pull=never",
            "--network=slirp4netns:allow_host_loopback=false", f"--publish=127.0.0.1:{port}:8080",
            "--userns=keep-id:uid=10001,gid=10001", "--user=10001:10001", "--cap-drop=ALL",
            "--security-opt=no-new-privileges", "--read-only",
            "--tmpfs=/tmp:rw,noexec,nosuid,nodev,size=16m", "--memory=768m", "--memory-swap=768m",
            "--cpus=1", "--pids-limit=256", "--log-driver=journald",
            f"--volume={data}:/var/lib/logcenter:rw",
            "--volume=/var/run/postgresql:/var/run/postgresql:ro",
            f"--env-file={ENV_FILE}", target]


def main():
    os.umask(0o077)
    user = pwd.getpwnam(ACCOUNT)
    if os.getuid() != user.pw_uid:
        raise RuntimeError("Run only as glpm_workspace, never as root")
    os.chdir(user.pw_dir)
    env = environment(user)
    state = Path(user.pw_dir) / ".local/share/glpm-logcenter"
    config = json.loads(CONFIG.read_text())
    if sys.argv[1:] == ["serve"]:
        release = state_read(state / "current.json")
        if not release:
            raise RuntimeError("No version deployed")
        command = container_command(release["image"], config["port"], state / "data")
        if "credentials" in release:
            env["LOGCENTER_CREDENTIALS"] = release["credentials"]
            command.insert(-1, "--env=LOGCENTER_CREDENTIALS")
        os.execve(command[0], command, env)
    if sys.argv[1:] != ["ssh"]:
        raise ValueError("Unsupported entry point")
    target = ssh_command(os.environ.get("SSH_ORIGINAL_COMMAND", ""))
    if target is None:
        release = state_read(state / "current.json")
        print(json.dumps({"image": release["image"] if release else None, "healthy": health(config["port"])}))
    else:
        def expired(*_):
            raise TimeoutError("Registry input timed out")
        signal.signal(signal.SIGALRM, expired)
        signal.alarm(15)
        try:
            auth = credentials(sys.stdin)
        finally:
            signal.alarm(0)
        deploy(target, auth, config, state, env)


if __name__ == "__main__":
    try:
        main()
    except (Exception, KeyboardInterrupt) as error:
        # Expected errors deliberately exclude credentials and child output.
        message = str(error) if isinstance(error, (ValueError, RuntimeError)) else type(error).__name__
        print("LogCenter: " + message, file=sys.stderr)
        sys.exit(1)
