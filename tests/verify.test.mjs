import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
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

function verify(cwd, mode, expected, ...args) {
  const result = spawnSync(process.execPath, ['scripts/verify.mjs', mode, ...args], {
    cwd, windowsHide: true, encoding: 'utf8',
  });
  assert.equal(result.status, expected, result.stderr);
  const report = JSON.parse(result.stdout);
  assert.equal(report.passed, expected === 0);
  return { ...report, log: result.stderr };
}

test('affected catches failures in consumers of a shared Go package', t => {
  const cwd = sample(t);
  const git = (...args) => execFileSync('git', args, { cwd, encoding: 'utf8', windowsHide: true });
  const write = (path, content) => writeFileSync(join(cwd, path), content + '\n');
  for (const dir of ['internal/shared', 'internal/direct', 'internal/probe', 'internal/other', 'cmd/app']) {
    mkdirSync(join(cwd, dir), { recursive: true });
  }
  write('go.mod', 'module example.test/verify\n\ngo 1.25');
  write('internal/shared/value.go', 'package shared\nconst Value = 1');
  write('internal/shared/value_test.go', 'package shared');
  write('internal/direct/read.go', 'package direct\nimport "example.test/verify/internal/shared"\nconst Value = shared.Value');
  write('internal/probe/probe_test.go', 'package probe_test\nimport _ "example.test/verify/internal/shared"');
  write('internal/other/other.go', 'package other');
  write('cmd/app/main.go', 'package main\nimport "example.test/verify/internal/direct"\nconst Value = direct.Value');
  write('cmd/app/main_test.go', 'package main\nimport "testing"\nfunc TestValue(t *testing.T) { if Value != 1 { t.Fatal(Value) } }');
  git('init', '-q');
  git('config', 'core.autocrlf', 'false');
  git('add', '.');
  const base = git('write-tree').trim();

  write('internal/shared/value_test.go', 'package shared\n// test only');
  assert.deepEqual(verify(cwd, 'affected', 0, base).scope, ['./internal/shared']);
  write('internal/shared/value.go', 'package shared\nconst Value = 2');
  const report = verify(cwd, 'affected', 1, base);
  assert.deepEqual(report.scope, ['./cmd/app', './internal/direct', './internal/probe', './internal/shared']);
  assert.match(report.log, /--- FAIL: TestValue/);
  assert.equal(report.steps.at(-1).id, 'go.test');
  assert.equal(report.steps.at(-1).exit, 1);
});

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
