#!/usr/bin/python3 -I
"""Restricted LogCenter console on the existing service and database account."""
import fcntl
import ipaddress
import json
import os
from pathlib import Path
import pwd
import re
import selectors
import shlex
import signal
import subprocess
import sys
import time
from urllib.parse import unquote, urlsplit
from urllib.request import ProxyHandler, build_opener

ACCOUNT = 'glpm_workspace'
HELPER = '/usr/local/libexec/glpm-logcenter-operator.py'
DEPLOY_HELPER = '/usr/local/libexec/glpm-logcenter.py'
SERVICE = 'glpm-logcenter.service'
CONTAINER = 'glpm-logcenter'
COUNTS = {'50', '100', '200', '500', '1000'}
HELP = 'Команды: status | logs [50|100|200|500|1000] | restart | help | exit'
IMAGE = re.compile(r'ghcr\.io/injent/glpmlogcenter@sha256:[0-9a-f]{64}')


def parse(value):
    if len(value)>128 or any(ord(char)<32 for char in value):
        raise ValueError(HELP)
    parts = shlex.split(value)
    if parts in (['status'], ['restart'], ['help'], ['exit'], ['quit']):
        return ['exit'] if parts==['quit'] else parts
    if parts==['logs'] or (len(parts)==2 and parts[0]=='logs' and parts[1] in COUNTS):
        return parts
    raise ValueError(HELP)


def environment(user):
    return {'HOME':user.pw_dir,'USER':ACCOUNT,'LOGNAME':ACCOUNT,'PATH':'/usr/bin:/bin',
        'LANG':'C.UTF-8','XDG_RUNTIME_DIR':f'/run/user/{user.pw_uid}',
        'DBUS_SESSION_BUS_ADDRESS':f'unix:path=/run/user/{user.pw_uid}/bus'}


def sensitive_values():
    values = {}
    for line in Path('/etc/glpm-logcenter/app.env').read_text().splitlines():
        if '=' in line and not line.startswith('#'):
            name,value=line.split('=',1);values[name]=value
    secrets = {values.get('APP_SIGNING_KEY','')}
    for name in ('OPERATOR_KEYS','CI_KEYS'):
        secrets.update(json.loads(values.get(name,'{}')).values())
    config = json.loads(Path('/etc/glpm-logcenter/config.json').read_text())
    for value in (values.get('DATABASE_URL',''),config.get('database_url','')):
        if value:
            secrets.add(value)
            password=urlsplit(value).password
            if password:secrets.update((password,unquote(password)))
    return {value for value in secrets if isinstance(value,str) and value}


def redact(text, secrets):
    for secret in sorted(secrets,key=len,reverse=True):
        text=text.replace(secret,'<redacted>')
    return re.sub(r'(postgres(?:ql)?://[^:\s]+:)[^@\s]+@',r'\1<redacted>@',text)


def run(args,env,timeout=30):
    result=subprocess.run(args,env=env,cwd=env['HOME'],stdin=subprocess.DEVNULL,
        capture_output=True,text=True,timeout=timeout)
    if result.returncode:raise RuntimeError('Операция не выполнена. Проверьте logs.')
    return result.stdout.strip()


def logs(count,env):
    process=subprocess.Popen(['/usr/bin/podman','logs','--tail',count,CONTAINER],
        env=env,cwd=env['HOME'],stdin=subprocess.DEVNULL,stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,start_new_session=True)
    data=bytearray();truncated=False;deadline=time.monotonic()+20
    selector=selectors.DefaultSelector();selector.register(process.stdout,selectors.EVENT_READ)
    try:
        while selector.get_map():
            if time.monotonic()>deadline:
                truncated=True;break
            for key,_ in selector.select(.25):
                block=os.read(key.fd,65536)
                if not block:selector.unregister(key.fileobj);break
                remaining=1024*1024-len(data)
                data.extend(block[:remaining])
                if len(block)>remaining:
                    truncated=True;break
            if truncated:break
    finally:
        selector.close()
        if not truncated and process.poll() is None:
            try:process.wait(timeout=1)
            except subprocess.TimeoutExpired:pass
        if process.poll() is None:
            os.killpg(process.pid,signal.SIGTERM)
            try:process.wait(timeout=3)
            except subprocess.TimeoutExpired:
                os.killpg(process.pid,signal.SIGKILL);process.wait()
        process.stdout.close()
    print(redact(data.decode('utf-8',errors='replace'),sensitive_values()),end='',flush=True)
    if truncated:print('\nВывод ограничен 1 МиБ или 20 секундами; запросите меньше строк.')
    if process.returncode and not truncated:raise RuntimeError('Журнал контейнера недоступен.')


def health(port):
    try:
        with build_opener(ProxyHandler({})).open(f'http://127.0.0.1:{port}/healthz',timeout=2) as response:
            return response.status==204,response.headers.get('X-LogCenter-Revision')
    except OSError:return False,None


def runner(parts):
    user=pwd.getpwnam(ACCOUNT)
    if os.getuid()!=user.pw_uid:raise PermissionError('Недопустимый пользователь сервиса.')
    env=environment(user)
    os.chdir(user.pw_dir)
    config=json.loads(Path('/etc/glpm-logcenter/config.json').read_text())
    port=config['port']
    if not isinstance(port,int) or not 1024<=port<=65535:raise RuntimeError('Некорректный порт сервиса.')
    state=Path(user.pw_dir)/'.local/share/glpm-logcenter'
    image=json.loads((state/'current.json').read_text())['image']
    if not IMAGE.fullmatch(image):raise RuntimeError('Некорректный образ сервиса.')
    if parts[0]=='logs':
        logs(parts[1] if len(parts)==2 else '200',env);return
    if parts==['status']:
        properties=run(['/usr/bin/systemctl','--user','show',SERVICE,'-p','ActiveState','-p','SubState','-p','MainPID'],env)
        ok,revision=health(port)
        print(json.dumps({'service':'LogCenter','properties':dict(line.split('=',1) for line in properties.splitlines()),
            'healthy':ok,'revision':revision,'image':image},ensure_ascii=False));return
    if parts!=['restart']:raise ValueError(HELP)
    with (state/'deploy.lock').open('a') as lock:
        try:fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
        except BlockingIOError:raise RuntimeError('Уже выполняется обновление или перезапуск. Повторите позже.') from None
        cooldown=state/'operator-restart.json'
        if cooldown.exists() and time.time()-json.loads(cooldown.read_text())['time']<30:
            raise RuntimeError('Между перезапусками должно пройти 30 секунд.')
        cooldown.write_text(json.dumps({'time':time.time()}));cooldown.chmod(0o600)
        run(['/usr/bin/systemctl','--user','restart',SERVICE],env,timeout=45)
        deadline=time.monotonic()+60
        while time.monotonic()<deadline:
            ok,revision=health(port)
            if ok:
                print(json.dumps({'restarted':True,'healthy':True,'revision':revision}));return
            time.sleep(.5)
        raise RuntimeError('Сервис перезапущен, но проверка состояния не прошла. Посмотрите logs.')


def audit(action,status):
    peer=os.environ.get('SSH_CONNECTION','').split(' ')[0]
    try:peer=str(ipaddress.ip_address(peer))
    except ValueError:peer='unknown'
    try:
        subprocess.run(['/usr/bin/logger','--tag','glpm-logcenter-operator','--',
            json.dumps({'operator':ACCOUNT,'action':action,'exitStatus':status,'peer':peer})],
            env={'PATH':'/usr/bin:/bin'},capture_output=True,timeout=3)
    except (OSError,subprocess.SubprocessError):pass


def invoke(parts):
    if parts==['help']:print(HELP);return 0
    if parts==['exit']:return 0
    audit(parts[0],None)
    try:runner(parts)
    except Exception:
        audit(parts[0],1);raise
    audit(parts[0],0)
    return 0


def main(argv=None):
    argv=sys.argv[1:] if argv is None else argv
    if argv and argv[0]=='run':
        parts=parse(' '.join(argv[1:]))
        if parts[0] not in ('status','logs','restart'):raise ValueError(HELP)
        runner(parts);return 0
    user=pwd.getpwnam(ACCOUNT)
    if argv not in (['ssh'],['deploy-ssh']) or os.getuid()!=user.pw_uid:
        raise PermissionError('Доступ запрещён.')
    original=os.environ.get('SSH_ORIGINAL_COMMAND','')
    if argv==['deploy-ssh'] and original.startswith('deploy '):
        if not IMAGE.fullmatch(original[len('deploy '):]):raise ValueError('Некорректный образ сервиса.')
        # Preserve stdin for the registry token and the existing audited deploy protocol.
        os.execve('/usr/bin/python3',['/usr/bin/python3','-I',DEPLOY_HELPER,'ssh'],
            dict(environment(user),SSH_ORIGINAL_COMMAND=original))
        return 0
    if original:
        try:return invoke(parse(original))
        except ValueError:
            audit('denied',2);raise
    print('Управление LogCenter. '+HELP,flush=True)
    if not sys.stdin.isatty():return 0
    while True:
        print('logcenter> ',end='',flush=True)
        value=sys.stdin.readline(257)
        if not value:return 0
        if len(value)>256:raise ValueError(HELP)
        try:
            parts=parse(value.rstrip('\r\n'))
            if parts==['exit']:return 0
            invoke(parts)
        except (ValueError,RuntimeError) as error:print(str(error),flush=True)


if __name__=='__main__':
    try:sys.exit(main())
    except KeyboardInterrupt:sys.exit(130)
    except (ValueError,RuntimeError,PermissionError) as error:
        print(str(error),file=sys.stderr);sys.exit(2)
    except Exception:
        print('Операция не выполнена. Обратитесь к администратору.',file=sys.stderr);sys.exit(1)
