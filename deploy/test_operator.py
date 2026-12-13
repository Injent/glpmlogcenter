from types import SimpleNamespace
import unittest
from unittest.mock import patch

import operator_access as operator
import install_operator as installer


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
        with patch.object(operator.pwd,'getpwnam',return_value=SimpleNamespace(pw_uid=1003)), \
             patch.object(operator.os,'getuid',return_value=1234),self.assertRaises(PermissionError):
            operator.main(['ssh'])

    def test_no_service_secrets_or_client_environment_are_forwarded(self):
        user=SimpleNamespace(pw_dir='/home/glpm_workspace',pw_uid=1003)
        with patch.dict(operator.os.environ,{'LD_PRELOAD':'/tmp/evil.so','PYTHONPATH':'/tmp','APP_SIGNING_KEY':'private'}):
            env=operator.environment(user)
        for key in ('LD_PRELOAD','PYTHONPATH','APP_SIGNING_KEY'):self.assertNotIn(key,env)
        self.assertEqual('/run/user/1003',env['XDG_RUNTIME_DIR'])

    def test_operations_run_as_the_existing_account_without_sudo(self):
        with patch.object(operator,'audit'),patch.object(operator,'runner') as runner, \
             patch.object(operator.subprocess,'call') as call:
            operator.invoke(['logs','500'])
        runner.assert_called_once_with(['logs','500'])
        call.assert_not_called()

    def test_ci_key_delegates_only_exact_pinned_deployments_to_the_unchanged_handler(self):
        user=SimpleNamespace(pw_uid=1003,pw_dir='/home/glpm_workspace')
        command='deploy ghcr.io/injent/glpmlogcenter@sha256:'+'a'*64
        with patch.object(operator.pwd,'getpwnam',return_value=user), \
             patch.object(operator.os,'getuid',return_value=1003), \
             patch.dict(operator.os.environ,{'SSH_ORIGINAL_COMMAND':command,'LD_PRELOAD':'evil'}), \
             patch.object(operator.os,'execve') as execute:
            self.assertEqual(0,operator.main(['deploy-ssh']))
        self.assertEqual(('/usr/bin/python3',['/usr/bin/python3','-I',operator.DEPLOY_HELPER,'ssh']),execute.call_args.args[:2])
        self.assertEqual(command,execute.call_args.args[2]['SSH_ORIGINAL_COMMAND'])
        self.assertNotIn('LD_PRELOAD',execute.call_args.args[2])

    def test_database_key_cannot_invoke_deployment_and_ci_key_rejects_bad_images(self):
        user=SimpleNamespace(pw_uid=1003,pw_dir='/home/glpm_workspace')
        target='deploy ghcr.io/injent/glpmlogcenter@sha256:'+'a'*64
        for mode,command in [('ssh',target),('deploy-ssh',target+'; id'),('deploy-ssh',target+'\n')]:
            with self.subTest(mode=mode,command=command), \
                 patch.object(operator.pwd,'getpwnam',return_value=user), \
                 patch.object(operator.os,'getuid',return_value=1003), \
                 patch.dict(operator.os.environ,{'SSH_ORIGINAL_COMMAND':command}), \
                 patch.object(operator,'audit'),self.assertRaises(ValueError):
                operator.main([mode])


class WorkspaceMigrationTests(unittest.TestCase):
    def test_key_identities_and_database_destination_are_preserved(self):
        old=('restrict,port-forwarding,permitopen="127.0.0.1:5432",command="/usr/sbin/nologin" ssh-ed25519 AAAA db\n'
             'restrict,command="/usr/bin/python3 -I /usr/local/libexec/glpm-logcenter.py ssh" ssh-ed25519 BBBB ci\n')
        updated=installer.updated_keys(old)
        self.assertEqual([line.partition(' ssh-ed25519 ')[2] for line in old.splitlines()],
            [line.partition(' ssh-ed25519 ')[2] for line in updated.splitlines()])
        self.assertIn('port-forwarding,permitopen="127.0.0.1:5432"',updated.splitlines()[0])
        self.assertNotIn('port-forwarding',updated.splitlines()[1])
        self.assertIn('deploy-ssh',updated.splitlines()[1])
        self.assertEqual(updated,installer.updated_keys(updated))

    def test_unknown_key_options_or_missing_keys_are_rejected(self):
        for value in ('ssh-ed25519 AAAA','restrict,command="bash" ssh-ed25519 AAAA','',
            installer.DB_OPTIONS+' ssh-ed25519 AAAA\n'):
            with self.subTest(value=value),self.assertRaises(ValueError):installer.updated_keys(value)

    def test_ssh_change_only_enables_terminal_for_the_existing_restricted_console(self):
        old='Match User glpm_workspace\n    PermitTTY no\n    AllowTcpForwarding local\nMatch all\n'
        updated=installer.updated_ssh(old)
        self.assertEqual(old.replace('PermitTTY no','PermitTTY yes'),updated)
        self.assertEqual(updated,installer.updated_ssh(updated))


if __name__=='__main__':unittest.main()
