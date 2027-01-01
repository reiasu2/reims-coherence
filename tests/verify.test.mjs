import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { copyFileSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';

function sample(t) {
  const dir = mkdtempSync(join(tmpdir(), 'verify-test-'));
  t.after(() => rmSync(dir, { recursive: true }));
  for (const folder of ['panel', 'scripts']) mkdirSync(join(dir, folder));
  for (const file of ['panel/app.js', 'panel/styles.css', 'panel/index.html', 'scripts/verify.mjs', 'scripts/build-panel.mjs']) {
    copyFileSync(file, join(dir, file));
  }
  return dir;
}

function verify(cwd, mode, expected) {
  const result = spawnSync(process.execPath, ['scripts/verify.mjs', mode], {
    cwd, windowsHide: true, encoding: 'utf8',
  });
  assert.equal(result.status, expected, result.stderr);
  const report = JSON.parse(result.stdout);
  assert.equal(report.passed, expected === 0);
  return report;
}

test('a Go failure stops full verification before successful panel tests can mask it', t => {
  const cwd = sample(t);
  verify(cwd, 'quick', 0);
  writeFileSync(join(cwd, 'go.mod'), 'module example.test/verify\n\ngo 1.25\n');
  writeFileSync(join(cwd, 'broken_test.go'), 'package verify\nimport "testing"\nfunc TestFail(t *testing.T){ t.Fail() }\n');
  mkdirSync(join(cwd, 'tests'));
  writeFileSync(join(cwd, 'tests/panel.test.mjs'), 'import "node:test";\n');
  const report = verify(cwd, 'full', 1);
  assert.equal(report.steps.at(-1).id, 'go.test');
  assert.equal(report.steps.at(-1).exit, 1);
});
