import { expect } from 'chai';
import isRepositoryRelativePath from '@/lib/path';

describe('isRepositoryRelativePath', () => {
  const accepted = [
    'ansible.cfg',
    'env-a/ansible.cfg',
    './env-a/ansible.cfg',
    'env-a/../env-b/ansible.cfg',
    'a/b/c/ansible.cfg',
  ];

  const rejected = [
    '',
    '   ',
    '/etc/ansible.cfg',
    '../ansible.cfg',
    'a/../../ansible.cfg',
    '..',
    '..\\ansible.cfg',
    'a\\..\\..\\ansible.cfg',
    'C:/ansible.cfg',
    'C:\\ansible.cfg',
    '\\\\server\\share\\ansible.cfg',
    'a:ansible.cfg',
  ];

  accepted.forEach((value) => {
    it(`accepts ${JSON.stringify(value)}`, () => {
      expect(isRepositoryRelativePath(value)).to.equal(true);
    });
  });

  rejected.forEach((value) => {
    it(`rejects ${JSON.stringify(value)}`, () => {
      expect(isRepositoryRelativePath(value)).to.equal(false);
    });
  });
});
