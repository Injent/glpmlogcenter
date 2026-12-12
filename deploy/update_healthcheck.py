#!/usr/bin/python3
"""One-time fix of the installed readiness check. Preserves SSH and app configuration."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import tempfile
import time

OLD_SHA256 = "e61ac2ab1e3ad1617b6486248824422648f3885b20c3efa89b9d1dd9021e25ba"
OLD = "return response.status == 200"
NEW = "return 200 <= response.status < 300"


def patched(original):
    if hashlib.sha256(original).hexdigest() != OLD_SHA256:
        raise RuntimeError("Unexpected installed helper version; refusing to overwrite")
    if original.count(OLD.encode()) != 1:
        raise RuntimeError("Unexpected health-check implementation")
    return original.replace(OLD.encode(), NEW.encode())


def main():
    if os.geteuid() != 0:
        raise RuntimeError("Run with sudo")
    os.umask(0o077)
    target = Path("/usr/local/libexec/glpm-logcenter.py")
    if target.is_symlink():
        raise RuntimeError("Unexpected symlink")
    before = target.read_bytes()
    if NEW.encode() in before and OLD.encode() not in before:
        print(json.dumps({"updated": False, "alreadyCorrect": True}))
        return
    after = patched(before)
    compile(after, str(target), "exec")
    backup = Path("/var/backups") / ("glpm-logcenter-healthcheck-" + time.strftime("%Y%m%d-%H%M%S") + ".py")
    shutil.copyfile(target, backup)
    backup.chmod(0o600)
    stat = target.stat()
    fd, temporary = tempfile.mkstemp(prefix=".glpm-logcenter-health-", dir=target.parent)
    try:
        with os.fdopen(fd, "wb") as stream:
            stream.write(after)
            stream.flush()
            os.fsync(stream.fileno())
        os.chown(temporary, stat.st_uid, stat.st_gid)
        os.chmod(temporary, stat.st_mode & 0o777)
        os.replace(temporary, target)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)
    print(json.dumps({"updated": True, "healthStatusCodes": "2xx", "backup": str(backup)}))


if __name__ == "__main__":
    main()
