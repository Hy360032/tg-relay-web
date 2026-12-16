import os
import secrets
import sqlite3
import tempfile
import unittest
from pathlib import Path

from vault import Vault, VaultError


class VaultTests(unittest.TestCase):
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.path = self.root / 'records.db'
        self.key = self.root / 'sample.key'
        self.key.write_bytes(secrets.token_bytes(32))
        self.key.chmod(0o600)
        self.db = sqlite3.connect(self.path, isolation_level=None)
        self.addCleanup(self.db.close)
        self.marker = secrets.token_hex(32)
        self.sample = {'credential': self.marker, 'nested': ['内容', 5, False]}

    def rows(self):
        return list(self.db.execute('SELECT name,nonce,ciphertext FROM vault ORDER BY name'))

    def test_disabled(self):
        v = Vault(self.db, '')
        self.assertFalse(v.enabled)
        v.set('test', self.sample)
        v.delete('test')
        self.assertIsNone(v.get('test'))
        self.assertFalse(list(self.db.execute('SELECT name FROM sqlite_master')))

    def test_fresh_nonce_and_restart(self):
        self.db.execute('PRAGMA journal_mode=WAL')
        v = Vault(self.db, str(self.key))
        self.assertTrue(v.enabled)
        name = '测试\x00/🦋'
        v.set(name, self.sample)
        first = self.rows()[0]
        v.set(name, self.sample)
        second = self.rows()[0]
        self.assertEqual(len(first[1]), 12)
        self.assertNotEqual(first[1], second[1])
        self.assertNotEqual(first[2], second[2])
        self.db.execute('PRAGMA wal_checkpoint(FULL)')
        for path in self.root.glob('records.db*'):
            self.assertNotIn(self.marker.encode(), path.read_bytes())
        other = sqlite3.connect(self.path)
        self.addCleanup(other.close)
        reopened = Vault(other, str(self.key))
        self.assertEqual(reopened.get(name), self.sample)
        reopened.delete(name)
        self.assertIsNone(v.get(name))

    def test_invalid_key_files(self):
        for path in [self.root, self.root / 'missing']:
            with self.assertRaises(VaultError):
                Vault(self.db, str(path))
        for size in (0, 31, 33, 64):
            self.key.write_bytes(secrets.token_bytes(size))
            with self.assertRaises(VaultError):
                Vault(self.db, str(self.key))

    @unittest.skipUnless(os.name == 'posix', 'NAS POSIX ownership/mode checks')
    def test_key_permissions_and_symlink(self):
        for mode in [0o644, 0o660, 0o700]:
            self.key.chmod(mode)
            with self.assertRaises(VaultError):
                Vault(self.db, str(self.key))
        self.key.chmod(0o400)
        Vault(self.db, str(self.key))
        link = self.root / 'link'
        link.symlink_to(self.key)
        with self.assertRaises(VaultError):
            Vault(self.db, str(link))

    def test_wrong_key_never_overwrites(self):
        v = Vault(self.db, str(self.key))
        self.key.write_bytes(secrets.token_bytes(32))
        other = Vault(self.db, str(self.key))
        v.set('one', self.sample)
        before = self.rows()
        with self.assertRaises(VaultError):
            Vault(self.db, str(self.key))
        for action in [lambda: other.get('one'), lambda: other.set('one', {}),
                       lambda: other.set('two', {}), lambda: other.delete('one')]:
            with self.assertRaises(VaultError) as caught:
                action()
            self.assertNotIn(self.marker, str(caught.exception))
            self.assertEqual(before, self.rows())
        self.assertEqual(v.get('one'), self.sample)

    def test_swap_and_tamper(self):
        v = Vault(self.db, str(self.key))
        v.set('one', self.sample)
        v.set('two', {'other': 2})
        for a,b in [('one','temp'),('two','one'),('temp','two')]:
            self.db.execute('UPDATE vault SET name=? WHERE name=?', (b,a))
        for name in ['one', 'two']:
            with self.assertRaises(VaultError):
                v.get(name)
        self.db.execute('UPDATE vault SET ciphertext=randomblob(32)')
        damaged = self.rows()
        with self.assertRaises(VaultError):
            v.set('one', self.sample)
        self.assertEqual(damaged, self.rows())
        with self.assertRaises(VaultError):
            Vault(self.db, str(self.key))

    def test_serialization_failure_keeps_record_and_caller_transaction(self):
        v = Vault(self.db, str(self.key))
        v.set('one', self.sample)
        self.db.execute('BEGIN')
        v.set('two', {})
        with self.assertRaises(VaultError):
            v.set('one', {'bad': object()})
        self.assertEqual(v.get('one'), self.sample)
        v.delete('one')
        self.assertTrue(self.db.in_transaction)
        self.assertIsNone(v.get('one'))
        self.db.rollback()
        self.assertIsNone(v.get('two'))
        self.assertEqual(v.get('one'), self.sample)
