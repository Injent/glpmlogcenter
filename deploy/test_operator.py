from types import SimpleNamespace
import unittest
from unittest.mock import patch

import operator_access as operator


class OperatorAccessTests(unittest.TestCase):
    def test_allowed_commands(self):
        for value in ('status','logs','logs 50','logs 100','logs 200','logs 500','logs 1000','restart','help','exit'):
            self.assertEqual(value.split(),operator.parse(value))

    def test_shell_commands_and_injections_are_rejected(self):
        for value in ('id','bash','sh -c id','cat /etc/shadow','status; id','status && id',
                'logs $(id)','logs 100 /etc/passwd','restart nginx','logs -f','logs 0',
                'logs 999999','status\nrestart','logs\x00','x'*129,'sudo -u root id','internal-sftp'):
            with self.subTest(value=value),self.assertRaises(ValueError):operator.parse(value)

    def test_secret_values_are_redacted(self):
        value='postgresql://user:database-password@localhost/db auth=operator-key signing=signing-key'
        safe=operator.redact(value,{'operator-key','signing-key','database-password'})
        for secret in ('database-password','operator-key','signing-key'):self.assertNotIn(secret,safe)

    def test_unknown_database_urls_also_hide_their_password(self):
        self.assertNotIn('other-password',operator.redact('postgres://name:other-password@host/db',set()))

    def test_only_service_account_can_run_operations(self):
        with patch.object(operator.pwd,'getpwnam',return_value=SimpleNamespace(pw_uid=1003)), \
             patch.object(operator.os,'getuid',return_value=1234),self.assertRaises(PermissionError):
            operator.runner(['status'])

    def test_only_operator_account_can_enter_ssh_console(self):
        with patch.object(operator.pwd,'getpwuid',return_value=SimpleNamespace(pw_name='other')),self.assertRaises(PermissionError):
            operator.main(['ssh'])

    def test_no_service_secrets_or_client_environment_are_forwarded(self):
        user=SimpleNamespace(pw_dir='/home/glpm_workspace',pw_uid=1003)
        with patch.dict(operator.os.environ,{'LD_PRELOAD':'/tmp/evil.so','PYTHONPATH':'/tmp','APP_SIGNING_KEY':'private'}):
            env=operator.environment(user)
        for key in ('LD_PRELOAD','PYTHONPATH','APP_SIGNING_KEY'):self.assertNotIn(key,env)
        self.assertEqual('/run/user/1003',env['XDG_RUNTIME_DIR'])

    def test_operations_use_only_fixed_sudo_target(self):
        with patch.object(operator,'audit'),patch.object(operator.subprocess,'call',return_value=0) as call:
            operator.invoke(['logs','500'])
        self.assertEqual(['/usr/bin/sudo','-n','-u','glpm_workspace','--',operator.HELPER,'run','logs','500'],call.call_args.args[0])
        self.assertNotIn('shell',call.call_args.kwargs)


if __name__=='__main__':unittest.main()
