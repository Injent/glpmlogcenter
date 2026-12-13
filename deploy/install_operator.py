#!/usr/bin/python3
"""Add service operations to the existing account; optionally remove the old operator."""
import hashlib
import json
import os
from pathlib import Path
import pwd
import re
import subprocess
import sys
import tempfile

ACCOUNT='glpm_workspace'
OLD_USER='logcenter_elisey'
HELPER=Path('/usr/local/libexec/glpm-logcenter-operator.py')
DEPLOY_HELPER=Path('/usr/local/libexec/glpm-logcenter.py')
SSH=Path('/etc/ssh/sshd_config.d/60-glpm-workspace.conf')
KEYS=Path('/etc/ssh/authorized_keys/glpm_workspace')
OLD_FILES=(Path('/etc/ssh/sshd_config.d/61-glpm-logcenter-operator.conf'),
    Path('/etc/ssh/authorized_keys')/OLD_USER,Path('/etc/sudoers.d/glpm-logcenter-operator'))
DB_OPTIONS=f'restrict,pty,port-forwarding,permitopen="127.0.0.1:5432",command="/usr/bin/python3 -I {HELPER} ssh"'
CI_OPTIONS=f'restrict,pty,command="/usr/bin/python3 -I {HELPER} deploy-ssh"'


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


def updated_keys(value):
    result=[];kinds=[]
    for line in value.splitlines():
        if not line.strip():continue
        options,separator,key=line.partition(' ssh-ed25519 ')
        if not separator or not re.fullmatch(r'[A-Za-z0-9+/=]+(?: [^\r\n]+)?',key):
            raise ValueError('Unexpected public-key format')
        if options in ('restrict,port-forwarding,permitopen="127.0.0.1:5432",command="/usr/sbin/nologin"',DB_OPTIONS):
            options=DB_OPTIONS;kinds.append('database')
        elif options in ('restrict,command="/usr/bin/python3 -I /usr/local/libexec/glpm-logcenter.py ssh"',CI_OPTIONS):
            options=CI_OPTIONS;kinds.append('deployment')
        else:raise ValueError('Unexpected key restrictions; refusing to replace them')
        result.append(options+' ssh-ed25519 '+key)
    if sorted(kinds)!=['database','deployment']:raise ValueError('Expected one DB key and one CI key')
    return '\n'.join(result)+'\n'


def updated_ssh(value):
    result,count=re.subn(r'(?m)^(\s*PermitTTY )no$',r'\1yes',value)
    if count==0 and re.search(r'(?m)^\s*PermitTTY yes$',value):return value
    if count!=1:raise ValueError('Expected one existing PermitTTY setting')
    return result


def verify():
    expected=['forcecommand none','permittty yes','passwordauthentication no',
        'kbdinteractiveauthentication no','authenticationmethods publickey',
        'allowtcpforwarding local','permitopen 127.0.0.1:5432','permitlisten none',
        'allowagentforwarding no','permituserrc no','permituserenvironment no',
        f'authorizedkeysfile {KEYS}']
    options=effective(ACCOUNT)
    assert all(value in options for value in expected),'Incomplete SSH restrictions'
    assert updated_keys(KEYS.read_text())==KEYS.read_text()
    assert not any(path.exists() for path in OLD_FILES)


def install(source):
    user=pwd.getpwnam(ACCOUNT)
    assert user.pw_uid>=1000 and user.pw_shell=='/bin/sh'
    assert set(os.getgrouplist(ACCOUNT,user.pw_gid))=={user.pw_gid}
    before_roles={name:effective(name) for name in ('rcfhrz','unlisted_probe')}
    old_deploy=DEPLOY_HELPER.read_bytes()
    files=(HELPER,SSH,KEYS,*OLD_FILES)
    originals={path:(path.read_bytes(),path.stat().st_mode&0o777) if path.exists() else None for path in files}
    backup=Path(tempfile.mkdtemp(prefix='glpm-workspace-operator-',dir='/var/backups'))
    for index,(path,data) in enumerate(originals.items()):
        if data is not None:
            target=backup/f'{index}-{path.name}';target.write_bytes(data[0]);target.chmod(0o600)
    (backup/'paths.json').write_text(json.dumps({str(index):str(path) for index,path in enumerate(files)}))
    try:
        write(HELPER,source.read_bytes(),0o755)
        write(KEYS,updated_keys(KEYS.read_text()).encode(),0o644)
        write(SSH,updated_ssh(SSH.read_text()).encode(),0o644)
        for path in OLD_FILES:path.unlink(missing_ok=True)
        run(['/usr/sbin/sshd','-t']);run(['/usr/sbin/visudo','-c'])
        verify()
        assert all(effective(name)==old for name,old in before_roles.items()),'Other SSH roles changed'
        assert DEPLOY_HELPER.read_bytes()==old_deploy,'CI deployment handler changed'
        run(['/usr/bin/systemctl','reload','ssh'])
    except BaseException:
        for path,data in originals.items():
            if data is None:path.unlink(missing_ok=True)
            else:write(path,data[0],data[1])
        run(['/usr/sbin/sshd','-t']);run(['/usr/bin/systemctl','reload','ssh'])
        raise
    print(json.dumps({'installed':True,'user':ACCOUNT,'commands':['status','logs','restart','help','exit'],
        'dbTunnelPreserved':True,'ciDeploymentHandlerUnchanged':True,'sudoRequired':False,
        'oldOperatorAccessDisabled':True,'backup':str(backup)}))


def remove_old_user():
    # Run only after testing the new SSH entry point with both existing keys.
    verify()
    try:user=pwd.getpwnam(OLD_USER)
    except KeyError:
        print(json.dumps({'removed':True,'user':OLD_USER,'alreadyAbsent':True}));return
    home=Path('/home')/OLD_USER
    assert user.pw_uid>=1000 and user.pw_dir==str(home)
    assert set(os.getgrouplist(OLD_USER,user.pw_gid))=={user.pw_gid}
    if home.exists():assert home.resolve()==home and home.is_dir() and home.stat().st_uid==0
    # Terminate only sessions of the obsolete account, never the service account.
    subprocess.run(['/usr/bin/loginctl','terminate-user',OLD_USER],cwd='/',capture_output=True,timeout=15)
    run(['/usr/sbin/userdel',OLD_USER])
    try:pwd.getpwnam(OLD_USER)
    except KeyError:pass
    else:raise RuntimeError('Old account still exists')
    if home.exists() and not any(home.iterdir()):home.rmdir()
    print(json.dumps({'removed':True,'user':OLD_USER,'homeRemoved':not home.exists(),
        'workspacePreserved':pwd.getpwnam(ACCOUNT).pw_uid>=1000}))


def main():
    if os.geteuid()!=0:raise RuntimeError('Run with sudo')
    source=Path(__file__).with_name('operator_access.py')
    payload=json.loads(Path(sys.argv[1]).read_text())
    assert hashlib.sha256(source.read_bytes()).hexdigest()==payload['helperSha256']
    if sys.argv[2:]==['--remove-old-user']:remove_old_user()
    elif not sys.argv[2:]:install(source)
    else:raise ValueError('Unknown installer arguments')


if __name__=='__main__':main()
