// Run from the source root. stdout is the report, stderr is the command log.
import { execFileSync, spawnSync } from 'node:child_process';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const [, , mode, base = 'HEAD'] = process.argv;
if (!['quick', 'affected', 'full'].includes(mode) ||
    process.argv.length > (mode === 'affected' ? 4 : 3) ||
    (base !== 'HEAD' && !/^[a-f0-9]{40}$/.test(base))) {
  console.error('Usage: node scripts/verify.mjs quick | affected [base-sha] | full');
  process.exit(2);
}

function affected() {
  const git = (...args) => execFileSync('git', args, { encoding: 'utf8', windowsHide: true });
  // Unknown inputs, deletions and renames can affect other packages.
  if (git('ls-files', '-z', '--others', '--exclude-standard')) return 'full';
  const changes = git('diff', '--name-status', '-z', '--no-renames', base, '--').split('\0');
  changes.pop();
  const packages = new Set();
  let panel = false;
  for (let i = 0; i < changes.length; i += 2) {
    if (changes[i] !== 'M') return 'full';
    const path = changes[i + 1];
    if (/^(panel\/(app\.js|styles\.css|index\.html)|tests\/panel\.test\.mjs)$/.test(path)) {
      panel = true;
    } else if (/^(cmd|internal)\/[a-z0-9_/-]+\.go$/.test(path) && !path.startsWith('internal/protocol/')) {
      packages.add('./' + path.slice(0, path.lastIndexOf('/')));
    } else {
      return 'full';
    }
  }
  if (packages.size) return panel ? 'full' : [...packages].sort();
  return panel ? 'panel' : 'quick';
}

const scope = mode === 'affected' ? affected() : mode;
const temp = mkdtempSync(join(tmpdir(), 'reims-coherence-verify-'));
const steps = [];

function run(id, command, args, cwd = process.cwd()) {
  const start = performance.now();
  const result = spawnSync(command, args, {
    cwd, stdio: ['ignore', 2, 2], windowsHide: true,
    env: { ...process.env, TEMP: temp, TMP: temp, TMPDIR: temp },
  });
  const exit = result.status;
  steps.push({ id, command: [command, ...args].join(' ').replaceAll(temp, '<temp>'),
    exit, ms: Math.round(performance.now() - start) });
  if (result.error) throw result.error;
  if (exit !== 0) throw new Error(id + ' failed: ' + (exit ?? result.signal));
}

function panel() {
  run('panel.syntax', 'node', ['--check', 'panel/app.js']);
  mkdirSync(join(temp, 'panel'));
  copyFileSync('panel/index.html', join(temp, 'panel/index.html'));
  mkdirSync(join(temp, 'scripts'));
  copyFileSync('scripts/build-panel.mjs', join(temp, 'scripts/build-panel.mjs'));
  run('panel.build', 'node', ['scripts/build-panel.mjs'], temp);
  const html = join(temp, 'panel/panel/index.html');
  const start = performance.now();
  const equal = readFileSync('panel/index.html').equals(readFileSync(html));
  steps.push({ id: 'panel.bytes', command: 'compare panel/index.html', exit: equal ? 0 : 1,
    ms: Math.round(performance.now() - start) });
  if (!equal) throw new Error('Generated panel/panel/index.html differs from panel/index.html.');
}

const test = ['test', '-count=1', '-p', '1'];
try {
  if (Array.isArray(scope)) {
    run('go.test', 'go', [...test, ...scope]);
  } else {
    panel();
    if (scope === 'full') run('go.test', 'go', [...test, './...']);
    if (scope !== 'quick') run('panel.tests', 'node', ['--test', 'tests/panel.test.mjs']);
    if (scope === 'full') {
      run('go.build', 'go', ['build', '-o', join(temp, 'reims-coherence.exe'), './cmd/reims-coherence']);
    }
  }
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
} finally {
  try {
    rmSync(temp, { recursive: true });
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
  console.log(JSON.stringify({
    version: 2, project: 'reims-coherence', mode, scope, node: process.version,
    platform: process.platform, arch: process.arch, steps, passed: !process.exitCode,
  }));
}
