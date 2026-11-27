import { spawnSync } from 'node:child_process'
import { mkdtempSync, realpathSync, rmSync } from 'node:fs'
import { createRequire } from 'node:module'
import { tmpdir } from 'node:os'
import { basename, dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const require = createRequire(import.meta.url)
const web = fileURLToPath(new URL('..', import.meta.url))
const app = resolve(web, '..')
const temp = realpathSync(tmpdir())
const dir = mkdtempSync(join(temp, 'shareport-playwright-'))
try {
  const exe = join(dir, process.platform === 'win32' ? 'fixture.exe' : 'fixture')
  const fixture = spawnSync('go', ['test', '-c', '-o', exe, './internal/workbench'], { cwd: app, stdio: 'inherit' })
  if (fixture.status !== 0) {
    if (fixture.error) console.error(fixture.error.message)
    process.exitCode = fixture.status || 1
  } else {
    const tests = spawnSync(process.execPath, [require.resolve('@playwright/test/cli'), 'test', ...process.argv.slice(2)], {
      cwd: web, stdio: 'inherit', env: { ...process.env, SHAREPORT_FIXTURE_EXE: exe, SHAREPORT_FIXTURE_DIR: dir },
    })
    if (tests.error) console.error(tests.error.message)
    process.exitCode = tests.status ?? 1
  }
} finally {
  const target = realpathSync(dir)
  if (dirname(target) !== temp || !basename(target).startsWith('shareport-playwright-')) {
    throw new Error('Unexpected Playwright temporary directory')
  }
  rmSync(target, { recursive: true, force: true, maxRetries: 5, retryDelay: 250 })
}
