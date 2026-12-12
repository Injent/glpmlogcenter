#!/usr/bin/python3
"""Install a dedicated restricted LogCenter operator, without changing CI/DB keys."""
import base64
import hashlib
import json
import os
from pathlib import Path
import pwd
import re
import shutil
import subprocess
import sys
import tempfile

USER='logcenter_elisey'
ACCOUNT='glpm_workspace'
HOME=Path('/home')/USER
HELPER=Path('/usr/local/libexec/glpm-logcenter-operator.py')
SSH=Path('/etc/ssh/sshd_config.d/61-glpm-logcenter-operator.conf')
KEYS=Path('/etc/ssh/authorized_keys')/USER
SUDOERS=Path('/etc/sudoers.d/glpm-logcenter-operator')
COUNTS=('50','100','200','500','1000')


def run(args):
    result=subprocess.run(args,cwd='/',capture_output=True,text=True,timeout=30)
    if result.returncode:raise RuntimeError('Command failed: '+str(args[0])+' '+result.stderr[-1500:])
    return result.stdout.strip()


def effective(user):
    return sorted(run(['/usr/sbin/sshd','-T','-C',f'user={user},addr=198.51.100.10,host=client']).splitlines())


def write(path,data,mode):
    temporary=path.with_name(path.name+'.operator-next')
    temporary.write_bytes(data);temporary.chmod(mode);os.chown(temporary,0,0)
    os.replace(temporary,path)


def key_line(line):
    if '\n' in line or '\r' in line:raise ValueError('One public key per line is required')
    parts=line.split()
    if len(parts)<2 or parts[0]!='ssh-ed25519':raise ValueError('Expected an Ed25519 public key')
    raw=base64.b64decode(parts[1],validate=True)
    if len(raw)!=51 or raw[:19]!=b'\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20':
        raise ValueError('Invalid Ed25519 public key')
    return parts[0]+' '+parts[1]


def main():
    if os.geteuid()!=0:raise RuntimeError('Run with sudo')
    source=Path(__file__).with_name('operator_access.py')
    payload=json.loads(Path(sys.argv[1]).read_text())
    assert hashlib.sha256(source.read_bytes()).hexdigest()==payload['helperSha256']
    public_keys=sorted({key_line(value) for value in payload['keys']})
    assert public_keys and len(public_keys)<=5
    before_roles={name:effective(name) for name in ('rcfhrz',ACCOUNT)}
    workspace_keys=Path('/etc/ssh/authorized_keys/glpm_workspace').read_bytes()
    old_deploy=Path('/usr/local/libexec/glpm-logcenter.py').read_bytes()
    created=False
    try:operator=pwd.getpwnam(USER)
    except KeyError:
        run(['/usr/sbin/useradd','--no-create-home','--user-group','--home-dir',str(HOME),
            '--shell','/bin/sh','--comment','LogCenter restricted operator','--password','*',USER])
        operator=pwd.getpwnam(USER);created=True
    assert operator.pw_uid>=1000 and operator.pw_dir==str(HOME) and operator.pw_shell=='/bin/sh'
    assert set(os.getgrouplist(USER,operator.pw_gid))=={operator.pw_gid},'Operator has unexpected groups'
    if HOME.exists():
        assert HOME.is_dir() and not HOME.is_symlink() and HOME.stat().st_uid==0
    else:HOME.mkdir(mode=0o750)
    os.chown(HOME,0,operator.pw_gid);HOME.chmod(0o750)
    backup=Path(tempfile.mkdtemp(prefix='glpm-operator-20261212-',dir='/var/backups'))
    originals={path:path.read_bytes() if path.exists() else None for path in (HELPER,SSH,KEYS,SUDOERS)}
    for path,data in originals.items():
        if data is not None:
            target=backup/path.name;target.write_bytes(data);target.chmod(0o600)
    commands=['status','logs',*[f'logs {count}' for count in COUNTS],'restart']
    sudoers=(f'# Limited LogCenter operations; never root or a general service-user shell.\n'
        f'Defaults:{USER} env_reset, !setenv\n'+
        f'{USER} ALL=({ACCOUNT}) NOPASSWD: '+', '.join(str(HELPER)+' run '+command for command in commands)+'\n')
    ssh=f'''Match User {USER}
    AllowUsers {USER}
    AuthenticationMethods publickey
    PubkeyAuthentication yes
    PasswordAuthentication no
    KbdInteractiveAuthentication no
    DisableForwarding yes
    AllowTcpForwarding no
    AllowStreamLocalForwarding no
    AllowAgentForwarding no
    X11Forwarding no
    PermitTunnel no
    PermitUserRC no
    PermitTTY yes
    MaxSessions 2
    ClientAliveInterval 60
    ClientAliveCountMax 2
    ForceCommand {HELPER} ssh
    AuthorizedKeysFile {KEYS}
Match all
'''
    try:
        write(HELPER,source.read_bytes(),0o755)
        write(SUDOERS,sudoers.encode(),0o440)
        write(KEYS,('\n'.join('restrict,pty '+key for key in public_keys)+'\n').encode(),0o644)
        write(SSH,ssh.encode(),0o644)
        run(['/usr/sbin/visudo','-cf',str(SUDOERS)])
        run(['/usr/sbin/visudo','-c'])
        run(['/usr/sbin/sshd','-t'])
        after=effective(USER)
        expected=['passwordauthentication no','kbdinteractiveauthentication no','authenticationmethods publickey',
            'disableforwarding yes','allowtcpforwarding no','permittty yes',
            f'forcecommand {HELPER} ssh',f'authorizedkeysfile {KEYS}',f'allowusers {USER}']
        assert all(value in after for value in expected),'Effective SSH restrictions are incomplete'
        assert all(effective(name)==old for name,old in before_roles.items()),'Existing SSH settings changed'
        assert Path('/etc/ssh/authorized_keys/glpm_workspace').read_bytes()==workspace_keys
        assert Path('/usr/local/libexec/glpm-logcenter.py').read_bytes()==old_deploy
        run(['/usr/bin/systemctl','reload','ssh'])
    except BaseException:
        for path,data in originals.items():
            if data is None:path.unlink(missing_ok=True)
            else:write(path,data,0o440 if path==SUDOERS else (0o755 if path==HELPER else 0o644))
        run(['/usr/sbin/sshd','-t']);run(['/usr/bin/systemctl','reload','ssh'])
        if created:run(['/usr/sbin/usermod','--lock',USER])
        raise
    print(json.dumps({'installed':True,'user':USER,'keys':len(public_keys),
        'commands':['status','logs [50|100|200|500|1000]','restart','help','exit'],
        'interactiveRestrictedConsole':True,'passwordAuthentication':False,'portForwarding':False,
        'existingDbAndDeployAccessPreserved':True,'backup':str(backup)}))


if __name__=='__main__':main()
