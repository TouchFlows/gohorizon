import { execFileSync, spawn, type ChildProcess } from 'node:child_process'
import fs from 'node:fs'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { expect, test, type BrowserContext, type Page, type Response, type Route } from '@playwright/test'

// The whole point of this suite is that it is not a component test: the pages below are
// served by the compiled binary, from the embedded bundle, over a store the worker wrote.
// This file starts that service in `beforeAll` and ends it in `afterAll`, so nothing has to
// travel between processes: the config runs one worker, and the worker owns the setup.
//
// Hooks. An element the smoke has to find carries a second class beside its styling ones,
// named `<area>__<part>` and read as a class selector, as in `.jobs__detail` or
// `.outcome-chart__scale`. It is BEM-ish and appended rather than swapped in
// (`panel detail jobs__detail`, `shell__status pill pill--warn`), so the hook says what the
// element is and not how it is drawn, and restyling cannot move the smoke off it. There is
// no data-testid here: the class attribute is the only marker the pages carry, which is why
// a hook must not read like a style — a styling class can be renamed freely, a hook only
// with its reader.
//
// A hook exists exactly as long as a reader does. It is added when a test starts reading
// that element and deleted when the last one stops, so the name and the only test that reads
// it always land in the same commit; a hook nothing reads is dead markup that still looks
// load-bearing. The eight read today are .shell__status, .overview__workers,
// .panel__summary, .workers__supervisor, .jobs__detail, .outcome-chart__total,
// .outcome-chart__scale and .duration-chart__scale. Everything else in a className is
// styling. Where the assertion is about what a reader perceives — a heading, a labelled
// control, a field's label beside its value — the element is found by role, accessible name
// or structure instead, which is why most elements carry no hook at all.
//
// Coverage. This is not a checklist of every branch, and the cases below should not be read as
// though the suite drew all of them. Nothing here claims the suite is complete: it has claimed
// that three times and been wrong each time — the paragraph said nothing was left unread while
// the waiting lines on the Jobs and Metrics screens were drawn by the pages and read by nobody.
// What follows is where the work lives, not where it ends.
//
// A state that needs the store itself to break is dressed in the browser: a health answer is
// rewritten on its way through, /api/v1/jobs, /api/v1/failed, /api/v1/metrics and
// /api/v1/capabilities are answered on the way through, and the answers the two history screens
// wait on are held at the socket
// until the line they stand in for has been read. The pills, banners and waiting lines below
// are read against payloads this file wrote rather than phrases the page carries. The failed
// screen's waiting line is drawn and not read; its unavailable and failure lines are. All of it goes through
// the one `dress` helper at the bottom: a case names the endpoints it is dressing and turns the
// answer it wants read, so no case carries route plumbing of its own. The models behind them are
// read in web/src/view.test.ts, and the poll loop in web/src/useHealth.test.ts under fake timers,
// where its 5 s re-arm and the abort that ends it on unmount can be timed.
//
// Sign-in is the one state the whole suite needs rather than one case reaching for it: the API
// answers 401 without a session cookie, so every case is signed in from `beforeEach` and the
// one case that starts where an operator starts clears its own cookies, one ends its session
// under a loaded page to read the drop back to the form, two sign in as the administrator of a
// read-only deployment — one of the deployment it repairs, one of a deployment nothing repairs,
// whose read is answered as still read-only — and one signs
// in as the viewer on that same read-only deployment to read that the control is not drawn for
// it and the route refuses it, two sign in as the viewer the
// configuration also carries to read the refusal a role below operator gets — once on a worker's
// row and once from a failed attempt's panel — and one reads the audit records a sign-out and a
// sign-in leave in the service log, the one durable trace of a session action that until now
// only the Go tests had read. The credential is a password written here that
// the binary's own `passwd` hashes in `beforeAll`; no hash and no session key belongs in this
// file.
//
// What that leaves is a rule rather than a list: a branch the pages draw and no case reaches
// belongs in this paragraph, named, because staying unnamed is how it goes unread.

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..')
const fixture = path.join(root, 'tests', 'fixtures', 'laravel-app')

// The acceptance suite's fixture talks to the same disposable Redis database, under its
// own application and queue names, so this smoke cannot collide with it or with a service
// an operator is running elsewhere.
const redis = { host: '127.0.0.1', port: 6379, db: 15 }
const application = 'gohorizon-smoke'
const queue = 'gohorizon-smoke'
// A second queue, served by a two-worker supervisor: one page then carries a lone worker and
// a pool, which is the only way both ratio spellings reach a browser.
const extraQueue = 'gohorizon-smoke-extra'
// A third supervisor, one idle worker, whose worker this smoke kills: a SIGKILL is a crash
// to the supervisor, which replaces it with a growing backoff until the streak is a loop.
const crashy = 'crashy'
const crashyQueue = 'gohorizon-smoke-crashy'
// A deployment of the same fixture whose PHP refuses the capabilities command: the one case
// that reads an operator's dashboard beside a descriptor the application could not answer. Its
// supervisor serves a queue nothing is dispatched to, so it cannot take work from the service
// above.
const nocapsApplication = 'gohorizon-smoke-nocaps'
const nocapsQueue = 'gohorizon-smoke-nocaps'
// What the wrapper PHP writes to stderr for the capabilities command. The service publishes it
// as the descriptor's `error`, and both screens must repeat it rather than invent a reason.
const nocapsReason = 'the gohorizon/laravel package is not installed in this deployment'
// A second refusing deployment: the one a case repairs from the workers screen.
const adminApplication = 'gohorizon-smoke-admin'
const adminQueue = 'gohorizon-smoke-admin'
// A third refusing deployment, which no case repairs: the one whose answer to the administrator's
// read is that it is still read-only.
const stuckApplication = 'gohorizon-smoke-stuck'
const stuckQueue = 'gohorizon-smoke-stuck'
const openApplication = 'gohorizon-smoke-open'
const openQueue = 'gohorizon-smoke-open'
// A fourth refusing deployment, repaired from the failed screen. A repair is one-way, so every
// case that repairs needs a deployment of its own to leave read-only for the next.
const failedApplication = 'gohorizon-smoke-failed'
const failedQueue = 'gohorizon-smoke-failed'
const pollMs = 30_000

// The operator the smoke signs in as. The password is hashed by the binary itself before the
// service starts, and the key that signs the session cookie is an environment variable like
// the deployment's own; neither a hash nor a key is written into this file.
const smokeUser = 'smoke'
// A second user below the operator role the administrative routes require, so the refusal a
// role gets can be read from the page rather than only from the Go tests. One password is
// hashed once and serves both.
const viewerUser = 'viewer'
// The role the re-read control is drawn for and the service requires of the call. The third
// deployment's user holds it, so the control beside that deployment's banner is there to press.
const administratorRole = 'administrator'
const smokePassword = 'smoke-password'
const sessionCookie = 'gohorizon_session'
// The double-submit token a mutation has to echo. It is not HttpOnly, because the page reads it
// from its own jar, and this file reads it the same way.
const csrfCookie = 'gohorizon_csrf'
// At least 32 bytes, which is the length the service refuses to start below.
const sessionKey = 'gohorizon-smoke-session-key-0123456789abcdef'

// The service and the fixture read the same environment: the worker it launches is the
// Laravel application, so both sides must agree on the connection and the queue.
const fixtureEnv: NodeJS.ProcessEnv = {
  APP_NAME: application,
  APP_ENV: 'e2e',
  APP_KEY: 'base64:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=',
  QUEUE_CONNECTION: 'redis',
  // The failing fixture job is retried through the API, so the application has to keep it: a
  // `null` failer discards it and `queue:retry` would have nothing to push back. The file
  // failer is Laravel's own, in the fixture's storage, and no other suite shares this file.
  QUEUE_FAILED_DRIVER: 'file',
  REDIS_CLIENT: 'predis',
  REDIS_HOST: redis.host,
  REDIS_PORT: String(redis.port),
  REDIS_DB: String(redis.db),
  CACHE_STORE: 'file',
  SESSION_DRIVER: 'file',
  LOG_CHANNEL: 'errorlog',
  GOHORIZON_APPLICATION: application,
  GOHORIZON_ENVIRONMENT: 'e2e',
  GOHORIZON_REDIS_CONNECTION: 'default',
  GOHORIZON_TELEMETRY_BATCH: '1',
  REDIS_QUEUE_RETRY_AFTER: '10',
}

const php = commandOnPath('php')

// Why the smoke cannot run here, or null when it can. Everything is known when the file
// loads, so a machine without the flag, the fixture or PHP reports a skip instead of a
// failure — and CI fails on that skip rather than treating it as a pass.
const skipReason =
  process.env.GOHORIZON_E2E !== '1'
    ? 'set GOHORIZON_E2E=1 to run the browser smoke (see README)'
    : !fs.existsSync(path.join(fixture, 'vendor', 'autoload.php'))
      ? `fixture dependencies are not installed; run: cd ${fixture} && composer install`
      : php === null
        ? 'php is not on PATH'
        : null

let dir = ''
let base = ''
let service: ChildProcess | undefined
// The second deployment's address, and the process serving it. The capabilities probe runs
// once at startup, so a descriptor the application cannot answer is only reachable by starting
// a service against a package that cannot answer, not by breaking the one every case uses.
let nocapsBase = ''
let nocapsService: ChildProcess | undefined
// The executable the second deployment runs, kept so the case that proves a repair can install
// the package in place: the deployment keeps running against the same path.
let nocapsWrapper = ''
// The administrator's deployment: its address, its process, and the executable the case that
// re-reads from the browser repairs in place.
let adminBase = ''
let adminService: ChildProcess | undefined
let adminWrapper = ''
// The deployment the failed screen's case repairs through its own re-read control. Its wrapper is
// kept so the case can rewrite the executable the running deployment already invokes.
let failedBase = ''
let failedService: ChildProcess | undefined
let failedWrapper = ''
// The deployment nobody repairs: its address and the process serving it. Its user holds the
// administrator role, so the control is drawn beside an answer that will not change.
let stuckBase = ''
let stuckService: ChildProcess | undefined
// The deployment started without users: it has no session to read with, so the browser opens it without a sign-in.
let openBase = ''
let openService: ChildProcess | undefined
// session is the token the suite's direct calls to the API carry. The browser gets its own
// cookie of the same shape, set on its context before each case.
let session = ''
// failedAt is when the failing attempt finished, which is the minute the chart must draw it
// in: read from the API rather than from the clock the browser happens to see.
let failedAt = ''

test.describe('the dashboard against the real binary', () => {
  test.skip(skipReason !== null, skipReason ?? '')

  test.beforeAll(async () => {
    if (skipReason !== null || php === null) {
      return
    }
    // Building, the worker's first poll and a cold Chromium all happen outside a test body.
    test.setTimeout(120_000)

    		dir = fs.mkdtempSync(path.join(os.tmpdir(), 'gohorizon-smoke-'))
		const binary = path.join(dir, 'gohorizon')
    execFileSync('go', ['build', '-o', binary, './cmd/gohorizon'], { cwd: root, stdio: 'inherit' })

    const port = await freePort()
    base = `http://127.0.0.1:${port}`
    const configPath = path.join(dir, 'gohorizon.yaml')
    const passwordHash = execFileSync(binary, ['passwd', '-password', smokePassword], {
      encoding: 'utf8',
    }).trim()
    fs.writeFileSync(configPath, configYAML(port, dir, php, passwordHash))

    const log = fs.openSync(path.join(dir, 'gohorizon.log'), 'a')
    service = spawn(binary, ['run', '-config', configPath], {
      cwd: root,
      // Its own group, so afterAll can end the worker the supervisor started as well.
      detached: true,
      stdio: ['ignore', log, log],
      env: { ...process.env, ...fixtureEnv, GOHORIZON_SMOKE_SESSION_KEY: sessionKey },
    })
    fs.closeSync(log)

    // The listener is up before anything can be read, and every read below needs a session, so
    // the sign-in is what the first wait is for: it retries until the service answers it.
    await waitFor('accept a sign-in', async () => {
      session = await signIn()
      return true
    })

    await waitFor('report a queue depth', async () => {
      const report = (await getJSON(`${base}/api/v1/health`)) as { queues?: { depths?: unknown[] } }
      return Array.isArray(report.queues?.depths) && report.queues.depths.length > 0
    })

    // Both supervisors at their configured size before anything is read back: the ratios and
    // the aggregation word the pool, not a pool still starting.
    await waitFor('start every worker', async () => {
      const report = (await getJSON(`${base}/api/v1/health`)) as HealthReport
      const supervisors = report.supervisors ?? []
      return (
        supervisors.length === 3 &&
        supervisors.every((supervisor) => supervisor.running === supervisor.desired)
      )
    })

    // A previous run's failed jobs would be leftovers from another suite; this run starts
    // with an empty file so the job it retries is the one this setup dispatched.
    fs.rmSync(path.join(fixture, 'storage', 'framework', 'cache', 'failed-jobs.json'), {
      force: true,
    })

    dispatch(php, 'marker', path.join(dir, 'smoke-marker'))
    // A second job throws on purpose, so the failed screen has an attempt of its own to show.
    dispatch(php, 'fail')

    // The worker has to pick the jobs up and the recorder has to store them before a browser
    // can be asked to show them.
    await waitForJob('record the job the worker ran', `queue=${queue}`, (job) =>
      job.class === 'App\\Jobs\\RecordMarker',
    )

    const failed = await waitForJob(
      'record the exception the failed job threw',
      `queue=${queue}&outcome=failed`,
      (job) =>
        job.class === 'App\\Jobs\\AlwaysFails' &&
        job.exception?.message === 'the acceptance fixture always fails',
    )
    if (failed.finished_at === undefined || failed.finished_at === '') {
      throw new Error('the failed attempt is recorded without a finished_at')
    }
    failedAt = failed.finished_at

    // A second service against the same fixture through a PHP wrapper that refuses only
    // `gohorizon:capabilities`. Everything else the deployment runs still works, which is the
    // point: the failed store keeps listing, so the controls that the descriptor withholds are
    // read disappearing from a screen that has a record to act on.
    const nocapsPort = await freePort()
    nocapsBase = `http://127.0.0.1:${nocapsPort}`
    		// The wrapper is a file rather than the interpreter itself, so installing the package is a
		// change to what the deployment already runs — no restart and no configuration edit.
		nocapsWrapper = path.join(dir, 'php-nocaps')
		fs.writeFileSync(nocapsWrapper, refusingWrapper(php), { mode: 0o755 })
		const nocapsConfig = path.join(dir, 'gohorizon-nocaps.yaml')
		fs.writeFileSync(
        nocapsConfig,
        refusingConfigYAML(nocapsPort, dir, nocapsWrapper, passwordHash, {
          application: nocapsApplication,
          queue: nocapsQueue,
          name: 'GoHorizon smoke fixture without a capabilities answer',
          store: 'nocaps.db',
          users: [{ name: smokeUser, role: 'operator' }],
        }),
      )

    const nocapsLog = fs.openSync(path.join(dir, 'gohorizon-nocaps.log'), 'a')
    nocapsService = spawn(binary, ['run', '-config', nocapsConfig], {
      cwd: root,
      detached: true,
      stdio: ['ignore', nocapsLog, nocapsLog],
      env: { ...process.env, ...fixtureEnv, GOHORIZON_SMOKE_SESSION_KEY: sessionKey },
    })
    fs.closeSync(nocapsLog)

    // Listening is the 401 its session gate answers with; the descriptor and the worker it
    // starts are read by the case through the pages.
    await waitFor('listen on the deployment without a capabilities answer', async () => {
      const response = await fetch(`${nocapsBase}/api/v1/health`, {
        signal: AbortSignal.timeout(3_000),
      })
      return response.status === 401
    })

    // The administrator's deployment, refusing through an executable of its own, which the case
    // that re-reads from the browser rewrites in place. Its user holds the role that control is
    // drawn for, and it serves a queue nothing is dispatched to like the one above.
    const adminPort = await freePort()
    adminBase = `http://127.0.0.1:${adminPort}`
    adminWrapper = path.join(dir, 'php-admin')
    fs.writeFileSync(adminWrapper, refusingWrapper(php), { mode: 0o755 })
    const adminConfig = path.join(dir, 'gohorizon-admin.yaml')
    fs.writeFileSync(
      adminConfig,
      refusingConfigYAML(adminPort, dir, adminWrapper, passwordHash, {
        application: adminApplication,
        queue: adminQueue,
        name: 'GoHorizon smoke fixture read-only for an administrator',
        store: 'admin.db',
        // The administrator and, below them, the session the case reads the refusal with: a
        // role that may not ask for the read is never offered the control either.
        users: [
          { name: smokeUser, role: administratorRole },
          { name: viewerUser, role: 'viewer' },
        ],
      }),
    )

    const adminLog = fs.openSync(path.join(dir, 'gohorizon-admin.log'), 'a')
    adminService = spawn(binary, ['run', '-config', adminConfig], {
      cwd: root,
      detached: true,
      stdio: ['ignore', adminLog, adminLog],
      env: { ...process.env, ...fixtureEnv, GOHORIZON_SMOKE_SESSION_KEY: sessionKey },
    })
    fs.closeSync(adminLog)

    // Listening is the 401 its session gate answers with; the form on that origin is where the
    // case signs in, and the descriptor is read through the pages.
    await waitFor("listen on the administrator's deployment", async () => {
      const response = await fetch(`${adminBase}/api/v1/health`, {
        signal: AbortSignal.timeout(3_000),
      })
      return response.status === 401
    })

    const failedPort = await freePort()
    failedBase = `http://127.0.0.1:${failedPort}`
    failedWrapper = path.join(dir, 'php-failed')
    fs.writeFileSync(failedWrapper, refusingWrapper(php), { mode: 0o755 })
    const failedConfig = path.join(dir, 'gohorizon-failed.yaml')
    fs.writeFileSync(
      failedConfig,
      refusingConfigYAML(failedPort, dir, failedWrapper, passwordHash, {
        application: failedApplication,
        queue: failedQueue,
        name: 'GoHorizon smoke fixture read-only for the failed screen',
        store: 'failed.db',
        users: [{ name: smokeUser, role: administratorRole }],
      }),
    )

    const failedLog = fs.openSync(path.join(dir, 'gohorizon-failed.log'), 'a')
    failedService = spawn(binary, ['run', '-config', failedConfig], {
      cwd: root,
      detached: true,
      stdio: ['ignore', failedLog, failedLog],
      env: { ...process.env, ...fixtureEnv, GOHORIZON_SMOKE_SESSION_KEY: sessionKey },
    })
    fs.closeSync(failedLog)

    // Listening is the 401 its session gate answers with; the case signs in there and repairs it
    // from the page it is looking at.
    await waitFor("listen on the failed screen's deployment", async () => {
      const response = await fetch(`${failedBase}/api/v1/health`, {
        signal: AbortSignal.timeout(3_000),
      })
      return response.status === 401
    })

    // The deployment nobody repairs: the same refusal, served to an administrator. Its executable
    // is never rewritten, so what the launch read published is what every re-read of it finds, and
    // the control's answer is the still-read-only one rather than a repair.
    const stuckPort = await freePort()
    stuckBase = `http://127.0.0.1:${stuckPort}`
    const stuckWrapper = path.join(dir, 'php-stuck')
    fs.writeFileSync(stuckWrapper, refusingWrapper(php), { mode: 0o755 })
    const stuckConfig = path.join(dir, 'gohorizon-stuck.yaml')
    fs.writeFileSync(
      stuckConfig,
      refusingConfigYAML(stuckPort, dir, stuckWrapper, passwordHash, {
        application: stuckApplication,
        queue: stuckQueue,
        name: 'GoHorizon smoke fixture that stays read-only',
        store: 'stuck.db',
        users: [{ name: smokeUser, role: administratorRole }],
      }),
    )

    const stuckLog = fs.openSync(path.join(dir, 'gohorizon-stuck.log'), 'a')
    stuckService = spawn(binary, ['run', '-config', stuckConfig], {
      cwd: root,
      detached: true,
      stdio: ['ignore', stuckLog, stuckLog],
      env: { ...process.env, ...fixtureEnv, GOHORIZON_SMOKE_SESSION_KEY: sessionKey },
    })
    fs.closeSync(stuckLog)

    // A deployment started without users: it has no session to offer, so the browser opens it with no
    // sign-in, and its dead-letters screen has to say why it cannot list (docs/adr/0017).
    const openPort = await freePort()
    openBase = `http://127.0.0.1:${openPort}`
    const openConfig = path.join(dir, 'gohorizon-open.yaml')
    fs.writeFileSync(
      openConfig,
      refusingConfigYAML(openPort, dir, php, passwordHash, {
        application: openApplication,
        queue: openQueue,
        name: 'GoHorizon smoke fixture without users',
        store: 'open.db',
        users: [],
      }),
    )
    const openLog = fs.openSync(path.join(dir, 'gohorizon-open.log'), 'a')
    openService = spawn(binary, ['run', '-config', openConfig], {
      cwd: root,
      detached: true,
      stdio: ['ignore', openLog, openLog],
      env: { ...process.env, ...fixtureEnv, GOHORIZON_SMOKE_SESSION_KEY: sessionKey },
    })
    fs.closeSync(openLog)

    // The session route answers 404 with the wording of a service that has no authentication.
    await waitFor('listen on the deployment without users', async () => {
      const response = await fetch(`${openBase}/api/v1/session`, {
        signal: AbortSignal.timeout(3_000),
      })
      return response.status === 404
    })

    // Listening is the 401 its session gate answers with; the case signs in there and reads the
    // result of the read it asks for.
    await waitFor('listen on the deployment that stays read-only', async () => {
      const response = await fetch(`${stuckBase}/api/v1/health`, {
        signal: AbortSignal.timeout(3_000),
      })
      return response.status === 401
    })
  })

  test.afterAll(() => {
    if (skipReason !== null) {
      return
    }
    stopService(adminService)
    stopService(failedService)
    stopService(stuckService)
    stopService(openService)
    stopService(nocapsService)
    stopService(service)
    fs.rmSync(dir, { recursive: true, force: true })
  })

  // Every case runs signed in, which is what the pages need from the API they read. A fresh
  // session per case is also what keeps the case that signs out from signing the rest out:
  // signing out revokes the token itself, not only the browser's copy of it.
  test.beforeEach(async ({ context }) => {
    if (skipReason !== null) {
      return
    }
    session = await signIn()
    await context.addCookies([{ name: sessionCookie, value: session, url: base }])
  })

  test('a dashboard with no session asks for a sign-in and takes one', async ({ page, context }) => {
    // Every other case is signed in by the hook above; this one starts where an operator with
    // no cookie starts, which is the screen the service's 401s lead to.
    await context.clearCookies()

    await page.goto(`${base}/`)
    await expect(page.getByRole('heading', { name: 'Sign in', exact: true })).toBeVisible()
    // Nothing of the dashboard is drawn behind the form: its navigation and its status pill
    // are what a signed-out browser must not be given.
    await expect(page.getByRole('navigation')).toHaveCount(0)
    await expect(page.locator('.shell__status')).toHaveCount(0)

    // A wrong password is refused with the service's own answer, and the form stays where it
    // was rather than claiming a session it did not get.
    await page.getByLabel('Name').fill(smokeUser)
    await page.getByLabel('Password').fill('not-the-password')
    await page.getByRole('button', { name: 'Sign in', exact: true }).click()
    await expect(page.getByText('That name and password do not match.')).toBeVisible()
    await expect(page.getByRole('heading', { name: 'Sign in', exact: true })).toBeVisible()
    expect((await page.request.get(`${base}/api/v1/health`)).status()).toBe(401)

    // The right one opens the dashboard on the report the service hands the page after it.
    await expect(page.getByLabel('Password')).toHaveValue('')
    await page.getByLabel('Password').fill(smokePassword)
    const report = await answered<HealthReport>(
      page,
      (candidate) => candidate.url().includes('/api/v1/health') && candidate.ok(),
      () => page.getByRole('button', { name: 'Sign in', exact: true }).click(),
    )

    await expect(page.getByRole('heading', { name: 'Overview', exact: true })).toBeVisible()
    await expect(page.locator('.shell__status')).toHaveText(report.status)
    expect((await page.request.get(`${base}/api/v1/health`)).status()).toBe(200)

    // Signing out ends it on both sides: the pages give way to the form again, and the token
    // that was in the browser's jar no longer answers anything even if it is presented again.
    await page.getByRole('button', { name: /^Sign out/ }).click()
    await expect(page.getByRole('heading', { name: 'Sign in', exact: true })).toBeVisible()
    expect((await page.request.get(`${base}/api/v1/health`)).status()).toBe(401)
  })

  test('a session that ends mid-watch drops back to the sign-in screen', async ({ page }) => {
    const report = await readHealth(page, `${base}/`)
    await expect(page.getByRole('navigation')).toBeVisible()
    await expect(page.locator('.shell__status')).toHaveText(report.status)

    // The session ends under the page: signing out revokes the token, so the cookie the
    // browser holds stops being honoured while the screen is still polling. The token is the
    // one `beforeEach` put on this context, presented here directly, so the revocation is the
    // service's own act rather than an answer dressed in the browser.
    const ended = await fetch(`${base}/api/v1/session`, {
      method: 'DELETE',
      headers: { Cookie: `${sessionCookie}=${session}` },
    })
    expect(ended.status).toBe(204)

    // The token is dead before the page asks again, so the 401 its next poll reads is the
    // service refusing a session that ended, not a request this file broke.
    expect((await page.request.get(`${base}/api/v1/health`)).status()).toBe(401)

    // The next poll drops the dashboard instead of reporting a failed read: the page does not
    // claim the service is unreachable, which is the difference between this and a 500.
    await expect(page.getByRole('heading', { name: 'Sign in', exact: true })).toBeVisible({
      timeout: 20_000,
    })
    await expect(page.getByRole('navigation')).toHaveCount(0)
    await expect(page.getByText('Refresh failed:')).toHaveCount(0)

    // The way back is the same door: signing in again restores the pages the drop removed.
    await page.getByLabel('Name').fill(smokeUser)
    await page.getByLabel('Password').fill(smokePassword)
    await page.getByRole('button', { name: 'Sign in', exact: true }).click()
    await expect(page.getByRole('heading', { name: 'Overview', exact: true })).toBeVisible()
    await expect(page.getByRole('navigation')).toBeVisible()
  })

  test('signing out and back in leaves an audit record of each', async ({ page }) => {
    // The record is the only durable trace a session action leaves, so this reads it where an
    // operator would: the service log. Both actions go through the page, because the record
    // being checked is the one an operator's own action left rather than one a direct call in
    // this file made.
    await readHealth(page, `${base}/`)
    const before = auditLines().length

    await page.getByRole('button', { name: /^Sign out/ }).click()
    await expect(page.getByRole('heading', { name: 'Sign in', exact: true })).toBeVisible()

    await page.getByLabel('Name').fill(smokeUser)
    await page.getByLabel('Password').fill(smokePassword)
    await page.getByRole('button', { name: 'Sign in', exact: true }).click()
    await expect(page.getByRole('heading', { name: 'Overview', exact: true })).toBeVisible()

    // The service writes the record before it answers, so both are in the file by now; the
    // wait covers reading a file another process writes, not a missing write.
    await waitFor('write both audit records', async () => auditLines().length >= before + 2)

    const written = auditLines().slice(before)
    const signOut = written[written.length - 2]
    const signIn = written[written.length - 1]

    // The role is the one the configuration gives this user, read at the moment of the action
    // rather than remembered from whenever the session started.
    expect(signOut).toMatchObject({
      action: 'sign-out',
      outcome: 'allowed',
      user: smokeUser,
      role: 'operator',
    })
    expect(signIn).toMatchObject({
      action: 'sign-in',
      outcome: 'allowed',
      user: smokeUser,
      role: 'operator',
    })
    // The address is the client the service resolves, which on loopback is the browser itself.
    expect(signIn.address).toBe('127.0.0.1')
  })

  test('a service started without users opens without a sign-in and says the listing needs one', async ({ page }) => {
    // The deployment has no users, so there is no session to read the listing with and nothing to sign in
    // as. The browser opens it straight away, and the screen says why it cannot list beside its no-pipeline
    // message rather than offering a sign-in (docs/adr/0017).
    await page.goto(`${openBase}/#/dead`)
    await expect(page.getByRole('heading', { name: 'Dead letters', exact: true })).toBeVisible()
    await expect(
      page.getByText('Read-only: this service was started without users, so it has no sign-in and cannot list dead letters.'),
    ).toBeVisible()
    await expect(
      page.getByText('This service runs no native job pipeline, so it holds no dead letters.'),
    ).toBeVisible()
    await expect(page.getByRole('button', { name: 'Sign in', exact: true })).toHaveCount(0)
  })

  test('the dead-letters screen says the service runs no native pipeline and draws no listing', async ({ page }) => {
    // This deployment runs no native pipeline, so the screen has nothing to list. It says so in
    // place of the pipeline chips, the table and its actions (docs/adr/0017), and the browser is
    // the place that sees the rendered screen rather than the component's markup.
    await page.goto(`${base}/#/dead`)
    await expect(page.getByRole('heading', { name: 'Dead letters', exact: true })).toBeVisible()
    await expect(
      page.getByText('This service runs no native job pipeline, so it holds no dead letters.'),
    ).toBeVisible()
    await expect(page.getByRole('table')).toHaveCount(0)
    await expect(page.getByRole('button', { name: 'Requeue', exact: true })).toHaveCount(0)
    await expect(page.getByRole('button', { name: 'Purge', exact: true })).toHaveCount(0)
  })

  test('an operator restarts a worker and the restart is recorded', async ({ page }) => {
    // The target is a worker on the idle pool rather than the one the smoke's jobs run
    // through, so the restart interrupts nothing.
    const { pool, target } = idlePoolWorker(await readHealth(page, `${base}/#/workers`))

    const token = await csrfToken(page)
    const before = auditLines().length

    // The request carries the browser's session cookie and the token from its jar: the two
    // things the endpoint asks for, presented by the browser rather than borrowed here.
    const response = await page.request.post(`${base}/api/v1/workers/${target.uuid}/restart`, {
      headers: { 'X-CSRF-Token': token },
    })
    expect(response.status()).toBe(202)
    expect(await response.json()).toEqual({ worker: target.uuid, supervisor: pool.id })

    await waitFor('replace the restarted worker', () => recycled(pool, target))

    // The record is the one durable trace the action leaves, read from the service log where an
    // operator would find it.
    await waitFor('write the restart audit record', async () => restartRecord(before) !== undefined)
    const record = restartRecord(before)
    expect(record).toMatchObject({
      action: 'worker-restart',
      outcome: 'allowed',
      user: smokeUser,
      role: 'operator',
      detail: `supervisor ${pool.id}`,
    })
    expect(record?.address).toBe('127.0.0.1')
  })

  test('an operator restarts a worker from its row', async ({ page }) => {
    const { pool, target } = idlePoolWorker(await readHealth(page, `${base}/#/workers`))

    // The row is found by the uuid it prints and the control by its label, so neither needs a
    // hook: a role and a name already pick them out.
    const row = page.getByRole('row', { name: new RegExp(target.uuid) })
    await expect(row).toBeVisible()

    const before = auditLines().length
    await row.getByRole('button', { name: 'Restart', exact: true }).click()
    await expect(row.getByText('restart requested')).toBeVisible()

    await waitFor('replace the restarted worker', () => recycled(pool, target))

    // The record is the one durable trace the button leaves, written by the service the page
    // asked rather than by this file.
    await waitFor('write the restart audit record', async () => restartRecord(before) !== undefined)
    expect(restartRecord(before)).toMatchObject({
      action: 'worker-restart',
      outcome: 'allowed',
      user: smokeUser,
      role: 'operator',
      detail: `supervisor ${pool.id}`,
    })
  })

  test('a viewer is refused a restart with the service wording', async ({ page, context }) => {
    // The role gates the call rather than the screen, so a viewer is offered the control and
    // gets the service's own refusal; the page has to repeat that wording, not invent one.
    await signInAs(page, context, base, viewerUser)

    const { target } = idlePoolWorker(await readHealth(page, `${base}/#/workers`))
    const row = page.getByRole('row', { name: new RegExp(target.uuid) })
    await row.getByRole('button', { name: 'Restart', exact: true }).click()

    // `operator role required` is the wording the route's minimum produces. It arrives in place
    // of an answer, and the control is offered again because nothing was done to the worker.
    await expect(row.getByText('operator role required')).toBeVisible()
    await expect(row.getByText('restart requested')).toHaveCount(0)
    await expect(row.getByRole('button', { name: 'Restart', exact: true })).toBeEnabled()
  })

  test('the overview renders the service, its queues and its telemetry', async ({ page }) => {
    // Every number below comes from the health payload the page itself fetched, so this reads
    // the page against its own response instead of against literals. Both panels are found by
    // their heading rather than by a hook: an operator reads them by that heading too, and a
    // hook is only for what a heading or a role cannot pick out.
    const report = await readHealth(page, `${base}/`)

    await expect(page.getByRole('heading', { name: 'Overview' })).toBeVisible()
    // The status is read through the header's own hook, not through the pill's styling class.
    await expect(page.locator('.shell__status')).toHaveText(report.status)

    // One row per depth the driver inspected, with the counts it reported. A count it could
    // not sample reads "unknown", which is why the cells go through numberCell. The oldest
    // pending age is formatted from the browser's clock, so its shape is asserted on the
    // queues screen, where this same table is drawn, rather than twice here.
    const depths = report.queues.depths ?? []
    expect(depths.map((depth) => depth.queue).sort()).toEqual([crashyQueue, extraQueue, queue].sort())
    const queues = page.locator('section', {
      has: page.getByRole('heading', { name: 'Queues', exact: true }),
    })
    await expect(queues.locator('tbody tr')).toHaveCount(depths.length)
    for (const depth of depths) {
      const cells = queues
        .getByRole('row')
        .filter({ has: page.getByRole('cell', { name: depth.queue, exact: true }) })
        .getByRole('cell')
      await expect(cells.nth(0)).toHaveText(depth.queue)
      await expect(cells.nth(1)).toHaveText(numberCell(depth.pending))
      await expect(cells.nth(2)).toHaveText(numberCell(depth.reserved))
      await expect(cells.nth(3)).toHaveText(numberCell(depth.delayed))
    }

    // The counters are the ingestion tallies from that same payload, one row per label the
    // page words. The failure banner beside them is read in `the overview and queues screens
    // name what could not report` below, from an answer that reports ingestion failing.
    const counters = page
      .locator('section', { has: page.getByRole('heading', { name: 'Telemetry', exact: true }) })
      .locator('li')
    const tallies = [
      ['events', report.telemetry.events],
      ['duplicates', report.telemetry.duplicates],
      ['invalid', report.telemetry.invalid],
      ['errors', report.telemetry.errors],
    ] as const
    await expect(counters).toHaveCount(tallies.length)
    for (const [label, value] of tallies) {
      // The label and its value are separate spans, so the row is picked out by the label and
      // the value is then read on its own rather than as part of the row's text.
      const row = counters.filter({ hasText: label })
      await expect(row).toHaveCount(1)
      await expect(row.getByText(String(value), { exact: true })).toBeVisible()
    }
  })

  test('a failed refresh keeps the last report and says why it is old', async ({ page }) => {
    const report = await readHealth(page, `${base}/`)
    const depths = report.queues.depths ?? []
    if (depths.length === 0) {
      throw new Error('the health report listed no queues for the failed poll to keep on screen')
    }
    await expect(page.locator('.shell__status')).toHaveText(report.status)

    // The service is healthy for every other case, so the poll is broken from the browser
    // side: the page's next health request answers 500, and the polls after it go through.
    // Intercepting the request the page itself makes is the only way to fail one without
    // breaking the store for the cases that follow.
    const health = await dress(page, '**/api/v1/health')
    health.answer({ kind: 'status', status: 500 })

    // The reason is the page's own wording for a status it will not read, and what stays on
    // screen is the report whose numbers were just read: a blip may not blank the page.
    const banner = page.getByText('Refresh failed: /api/v1/health returned 500')
    await expect(banner).toBeVisible()
    await expect(banner).toContainText('Showing the last report.')
    await expect(page.locator('.shell__status')).toHaveText(report.status)
    const kept = page
      .locator('section', { has: page.getByRole('heading', { name: 'Queues', exact: true }) })
      .getByRole('row')
      .filter({ has: page.getByRole('cell', { name: depths[0].queue, exact: true }) })
    await expect(kept).toHaveCount(1)

    // The banner describes the refresh, not the report, so the next answer ends it.
    health.answer({ kind: 'through' })
    await expect(banner).toHaveCount(0)
  })

  test('the status pill warns when the service reports trouble', async ({ page }) => {
    const report = await readHealth(page, `${base}/`)
    const pill = page.locator('.shell__status')
    await expect(pill).toHaveText(report.status)
    await expect(pill).not.toHaveClass(/pill--warn/)

    // The service this suite starts is healthy for every other case, so the answers that make
    // the pill warn are dressed in the browser: each poll is forwarded and its own body comes
    // back with a different status line. The pill's text stays the status the page was told,
    // so both arms are read against the payload served here rather than a phrase written into
    // the page.
    const health = await dress(page, '**/api/v1/health')
    // A degraded lock answers 503 with its report still in the body, so the page has to warn
    // without any status string changing.
    health.answer({ kind: 'report', status: 503, edit: (body) => body })

    // One poll answers 503: the pill warns while its text is still the report's own status.
    await expect(pill).toHaveClass(/pill--warn/)
    await expect(pill).toHaveText(report.status)

    // The next answers 200 with a status that is not ok: the warning comes with the text.
    health.answer({ kind: 'report', edit: (body) => ({ ...body, status: 'shaky' }) })
    await expect(pill).toHaveText('shaky')
    await expect(pill).toHaveClass(/pill--warn/)

    // A healthy answer again drops the warning rather than leaving it stuck on.
    health.answer({ kind: 'through' })
    await expect(pill).toHaveText(report.status)
    await expect(pill).not.toHaveClass(/pill--warn/)
  })

  test('the shell says it is connecting until the first report arrives', async ({ page }) => {
    // The service is healthy and answers in milliseconds, so the state the shell draws without
    // a report would be gone before a reader saw it. The page's own first request is held at
    // the socket instead: nothing sleeps, and the test releases the answer once it has read
    // what is on screen.
    let releaseFirst!: () => void
    const firstAnswer = new Promise<void>((resolve) => {
      releaseFirst = resolve
    })
    // Every answer fails until the case is ready for one to succeed: a state that only lasts
    // until the next poll would be read on a timer, not by this test. The first request is
    // held, and it is the failure it is released into.
    const health = await dress(page, '**/api/v1/health')
    health.answer({ kind: 'status', status: 500, until: firstAnswer })

    const pill = page.locator('.shell__status')
    const waiting = page.getByText('Waiting for the first report…')
    await page.goto(`${base}/`)

    // Nothing has answered: the pill is the word for that, without the warn class, and the
    // shell says what it is waiting for.
    await expect(pill).toHaveText('connecting')
    await expect(pill).not.toHaveClass(/pill--warn/)
    await expect(waiting).toBeVisible()

    releaseFirst()

    // The refresh failed and there is still no report: the reason takes the waiting line's
    // place, the banner carries no suffix because there is no report to keep, and the pill is
    // still waiting for a first answer rather than naming one.
    await expect(page.getByText('Refresh failed: /api/v1/health returned 500', { exact: true })).toBeVisible()
    await expect(waiting).toHaveCount(0)
    await expect(pill).toHaveText('connecting')

    // One poll is let through, and the status the pill then names is the one that answer
    // carried.
    const report = await answered<HealthReport>(
      page,
      (candidate) => candidate.url().includes('/api/v1/health') && candidate.ok(),
      async () => {
        health.answer({ kind: 'through' })
      },
    )
    await expect(pill).toHaveText(report.status)
    await expect(pill).not.toHaveClass(/pill--warn/)
    await expect(waiting).toHaveCount(0)
  })

  test('the overview and queues screens name what could not report', async ({ page }) => {
    await readHealth(page, `${base}/`)

    // Both reasons are written into the answer the page is given below, so the banners are
    // read against this file's words rather than a phrase the page carries.
    const ingestion = 'redis is down'
    const inspection = 'goHorizon:inspect failed'

    // Nothing in the report this run just rendered has failed, so neither line is drawn, not
    // even with an empty reason: what appears below appears because the payload changed.
    await expect(page.getByText('Ingestion is failing:')).toHaveCount(0)
    await expect(page.getByText('Queue inspection failed:')).toHaveCount(0)

    // The service is healthy for every other case, so the failure is dressed in the browser:
    // each poll is forwarded and its own report comes back with ingestion failing and with the
    // inspector reporting an error, in the shape the API sends them. The rest of the report is
    // left as the service wrote it, so only these two lines change on screen.
    const failing = (body: HealthReport): HealthReport => ({
      ...body,
      telemetry: { ...body.telemetry, failing: true, last_error: ingestion },
      queues: { ...body.queues, error: inspection },
    })
    const unexplained = (body: HealthReport): HealthReport => ({
      ...body,
      telemetry: { ...body.telemetry, failing: true },
      queues: { ...body.queues, error: inspection },
    })
    const health = await dress(page, '**/api/v1/health')
    health.answer({ kind: 'report', edit: failing })

    const telemetryPanel = page.locator('section', {
      has: page.getByRole('heading', { name: 'Telemetry', exact: true }),
    })
    const queuesPanel = page.locator('section', {
      has: page.getByRole('heading', { name: 'Queues', exact: true }),
    })

    // The next poll brings both lines, each under the panel it belongs to and each naming the
    // reason the payload carried.
    await expect(telemetryPanel.getByText(`Ingestion is failing: ${ingestion}`)).toBeVisible()
    await expect(queuesPanel.getByText(`Queue inspection failed: ${inspection}`)).toBeVisible()

    // A failing ingestion with no reason in it has its own wording, rather than an empty line
    // where the reason would have been.
    health.answer({ kind: 'report', edit: unexplained })
    await expect(
      telemetryPanel.getByText('Ingestion is failing: ingestion is failing right now'),
    ).toBeVisible()

    // Queues draws the inspection banner from the same report, so the screen that lists the
    // queues says why it could not inspect them, and the ingestion line stays on Overview,
    // which is the only page with a telemetry panel.
    await page.getByRole('link', { name: 'All queues' }).click()
    await expect(page.getByRole('heading', { name: 'Queues', exact: true })).toBeVisible()
    await expect(page.getByText(`Queue inspection failed: ${inspection}`)).toBeVisible()
    // The prefix, not the wording it carried on Overview: a line drawn here with any reason at
    // all is a line this screen should not have.
    await expect(page.getByText('Ingestion is failing:')).toHaveCount(0)

    // A healthy answer again drops the banner instead of leaving it stuck on the screen.
    health.answer({ kind: 'through' })
    await expect(page.getByText(`Queue inspection failed: ${inspection}`)).toHaveCount(0)

    await page.getByRole('link', { name: 'Overview', exact: true }).click()
    await expect(page.getByRole('heading', { name: 'Overview', exact: true })).toBeVisible()
    await expect(page.getByText('Ingestion is failing: ingestion is failing right now')).toHaveCount(0)
  })

  test('the jobs and metrics screens say when their history cannot be read', async ({ page }) => {
    // Both screens read their own endpoint, so one knob decides what each of them is told: 503
    // is the answer for a service that will not serve the read — no metrics database, or an
    // application whose answer withholds it — and any other failure is the one that names the
    // status. Neither needs the store to break, which is why both lines are read here rather
    // than only in the models that word them. The 503 carries the service's sentence, which is
    // the half a screen could quietly drop.
    const refusal = 'the application reports no telemetry stream, so there are no events to show'
    const history = await dress(page, '**/api/v1/jobs*', '**/api/v1/metrics*')
    history.answer({ kind: 'status', status: 503, reason: refusal })

    const jobUnavailable = page.getByText('Job history is unavailable:')
    const jobFailure = page.getByText('Could not read job history: /api/v1/jobs returned 500')
    const historyUnavailable = page.getByText('History is unavailable:')
    const historyFailure = page.getByText('Could not read history: /api/v1/metrics returned 500')

    // A 503 is not an error: the screen repeats the service's reason and keeps working around
    // it, without claiming a failed read.
    await page.goto(`${base}/#/jobs`)
    await expect(jobUnavailable).toBeVisible()
    await expect(page.getByText(refusal)).toBeVisible()
    await expect(jobFailure).toHaveCount(0)

    // Any other status is a failure, and the line carries the status the page was answered
    // with. This screen does not poll, so it has to be asked again: it is left and re-entered
    // rather than waited on.
    history.answer({ kind: 'status', status: 500 })
    await page.getByRole('link', { name: 'Overview', exact: true }).click()
    await page.getByRole('link', { name: 'Jobs', exact: true }).click()
    await expect(jobFailure).toBeVisible()
    await expect(jobUnavailable).toHaveCount(0)

    // The metrics screen is told the same two ways and words its own lines from the same
    // statuses: the failure first, then the 503 it reaches by asking a different question.
    await page.getByRole('link', { name: 'Metrics', exact: true }).click()
    await expect(historyFailure).toBeVisible()
    await expect(historyUnavailable).toHaveCount(0)

    history.answer({ kind: 'status', status: 503, reason: refusal })
    await page.getByRole('button', { name: 'hourly', exact: true }).click()
    await expect(historyUnavailable).toBeVisible()
    await expect(page.getByText(refusal)).toBeVisible()
    await expect(historyFailure).toHaveCount(0)

    // A read that answers again clears the line rather than leaving it behind, and the jobs
    // screen does the same when it is next asked.
    history.answer({ kind: 'through' })
    await page.getByRole('button', { name: 'daily', exact: true }).click()
    await expect(historyUnavailable).toHaveCount(0)
    await expect(historyFailure).toHaveCount(0)

    await page.getByRole('link', { name: 'Jobs', exact: true }).click()
    await expect(jobUnavailable).toHaveCount(0)
    await expect(jobFailure).toHaveCount(0)
  })

  test('the jobs and metrics screens say they are still reading', async ({ page }) => {
    // A local service answers in milliseconds, so the line each screen draws while its read is
    // in flight would be gone before a reader saw it. Both answers are held at the socket and
    // released once the line has been read: nothing sleeps, and the line is read on the test's
    // terms rather than a timer's.
    // One screen at a time: leaving a screen aborts the read it had in flight, so a held answer
    // is released while the page that asked for it is still there to receive it.
    let releaseJobs!: () => void
    const jobsHeld = new Promise<void>((resolve) => {
      releaseJobs = resolve
    })
    const jobsRead = await dress(page, '**/api/v1/jobs*')
    jobsRead.answer({ kind: 'through', until: jobsHeld })

    const readingJobs = page.getByText('Reading job history…')

    // Nothing has answered the jobs screen: it says what it is waiting for, and no table is
    // drawn empty in the meantime.
    await page.goto(`${base}/#/jobs`)
    await expect(readingJobs).toBeVisible()

    // A request is parked at the gate, so the answer this line waits for has provably not been
    // sent: the line is read against an outstanding read rather than against the milliseconds
    // a local service leaves. A case that lost its hold cannot park, and fails here.
    await expect.poll(() => jobsRead.parked()).toBe(1)
    await expect(readingJobs).toBeVisible()

    // The answer is let through, and the line gives way to the screen it was standing in for.
    const jobsAnswered = page.waitForResponse(
      (candidate) => candidate.url().includes('/api/v1/jobs') && candidate.ok(),
    )
    releaseJobs()
    await jobsAnswered
    await expect(readingJobs).toHaveCount(0)

    // The metrics screen holds the same kind of line for its own read.
    let releaseHistory!: () => void
    const historyHeld = new Promise<void>((resolve) => {
      releaseHistory = resolve
    })
    const historyRead = await dress(page, '**/api/v1/metrics*')
    historyRead.answer({ kind: 'through', until: historyHeld })

    const readingHistory = page.getByText('Reading history…')
    await page.getByRole('link', { name: 'Metrics', exact: true }).click()
    await expect(readingHistory).toBeVisible()

    // Parked here too, so the same claim holds on this screen.
    await expect.poll(() => historyRead.parked()).toBe(1)
    await expect(readingHistory).toBeVisible()

    const historyAnswered = page.waitForResponse(
      (candidate) => candidate.url().includes('/api/v1/metrics') && candidate.ok(),
    )
    releaseHistory()
    await historyAnswered
    await expect(readingHistory).toHaveCount(0)
    await expect(page.getByText(/^Outcomes per minute for /)).toBeVisible()
  })

  test('leaving a screen mid-read leaves no error on the page', async ({ page }) => {
    // A screen aborts its read when it unmounts, and an aborted read is this file's question
    // withdrawn, not the service refusing to answer. A held answer is the only way to reach
    // that state on purpose: the read is parked, the screen goes away beneath it, and the
    // answer is released into a request the page has already given up on.
    let release!: () => void
    const held = new Promise<void>((resolve) => {
      release = resolve
    })
    const jobs = await dress(page, '**/api/v1/jobs*')
    jobs.answer({ kind: 'through', until: held })

    const readingJobs = page.getByText('Reading job history…')
    const jobError = page.getByText('Could not read job history:')

    await page.goto(`${base}/#/jobs`)
    await expect.poll(() => jobs.parked()).toBe(1)
    await expect(readingJobs).toBeVisible()

    // Away while the read is outstanding: the jobs screen unmounts and aborts its request.
    const withdrawn = page.waitForEvent('requestfailed', {
      predicate: (request) => request.url().includes('/api/v1/jobs'),
      timeout: 10_000,
    })
    await page.getByRole('link', { name: 'Metrics', exact: true }).click()
    await expect(page.getByRole('heading', { name: 'Metrics', exact: true })).toBeVisible()

    // The read really was withdrawn rather than merely left outstanding: the page aborted it,
    // which is the only reason the answer released below has nobody left to reach.
    expect((await withdrawn).failure()?.errorText).toContain('ABORTED')
    release()

    // Nothing about the aborted read is reported on the screen the reader moved to, and the
    // read that screen makes for itself is asked and answered as usual.
    await expect(page.getByText(/^Outcomes per minute for /)).toBeVisible()
    await expect(jobError).toHaveCount(0)

    // Back on the jobs screen the abandoned read left nothing behind: no failure line, no
    // unavailable line, and a read of its own drawn in their place.
    await page.getByRole('link', { name: 'Jobs', exact: true }).click()
    await expect(page.getByRole('heading', { name: 'Jobs', exact: true })).toBeVisible()
    await expect(page.locator('tbody tr').first()).toBeVisible()
    await expect(jobError).toHaveCount(0)
    await expect(page.getByText('Job history is unavailable:')).toHaveCount(0)
    await expect(readingJobs).toHaveCount(0)
  })

  test('a filter that replaces a read in flight leaves only the answer it asked for', async ({ page }) => {
    // A screen that stays mounted still replaces its read when the question changes: a filter
    // is a new query, so the screen aborts the read for the old one and asks again from where
    // it is. Leaving the screen hides that — the answer lands on a screen nobody is on — while
    // here the old read's answer lands on the screen that is still drawing the new one.
    //
    // Both reads are held at the socket, because the state under test only lasts while the
    // superseding read is outstanding: an aborted read is only able to write over the screen
    // until the read that replaced it answers.
    let release!: () => void
    const held = new Promise<void>((resolve) => {
      release = resolve
    })
    const jobs = await dress(page, '**/api/v1/jobs*')
    jobs.answer({ kind: 'through', until: held })

    const readingJobs = page.getByText('Reading job history…')
    const jobError = page.getByText('Could not read job history:')

    await page.goto(`${base}/#/jobs`)
    await expect.poll(() => jobs.parked()).toBe(1)
    await expect(readingJobs).toBeVisible()

    // The filter is changed while the first read is parked, so the screen is still mounted when
    // its own read is withdrawn: the queue the first read asked for is not the one the second
    // does, which is what tells the two apart in the browser's own events.
    const withdrawn = page.waitForEvent('requestfailed', {
      predicate: (request) => request.url().includes('/api/v1/jobs?') && !request.url().includes('queue='),
      timeout: 10_000,
    })
    const superseding = page.waitForRequest(
      (request) => request.url().includes('/api/v1/jobs?') && request.url().includes(`queue=${queue}`),
    )
    await page.getByLabel('Queue').selectOption(queue)

    // The first read really was aborted rather than merely left outstanding, and the second was
    // asked for, so the two parked below are the replaced answer and its replacement.
    expect((await withdrawn).failure()?.errorText).toContain('ABORTED')
    await superseding

    // Both are at the gate now. The replaced answer can only reach this screen here, with the
    // read that replaced it still outstanding, and an aborted read treated as a failure would
    // take the waiting line's place with an error the service never reported.
    await expect.poll(() => jobs.parked()).toBe(2)
    await expect(readingJobs).toBeVisible()
    await expect(jobError).toHaveCount(0)

    release()

    // The answer the screen asked for last is the one it draws, and the read it gave up on
    // leaves nothing behind: no failure line, no unavailable line, no waiting line.
    await expect(page.getByRole('cell', { name: 'App\\Jobs\\RecordMarker', exact: true })).toBeVisible()
    await expect(readingJobs).toHaveCount(0)
    await expect(jobError).toHaveCount(0)
    await expect(page.getByText('Job history is unavailable:')).toHaveCount(0)
  })

  test('a filter that replaces a metrics read in flight leaves only the answer it asked for', async ({ page }) => {
    // The jobs screen proved the shape of this; the metrics screen holds the same pair of abort
    // guards, and until now only the unmount case reached them. A resolution is a new question,
    // so the chip re-runs the read from the screen the reader is still on. It is the chip rather
    // than the queue select because the queue the screen opens on is whichever the report lists
    // first, while the resolution it opens on is its own.
    let release!: () => void
    const held = new Promise<void>((resolve) => {
      release = resolve
    })
    const metrics = await dress(page, '**/api/v1/metrics*')
    metrics.answer({ kind: 'through', until: held })

    const readingHistory = page.getByText('Reading history…')
    const historyError = page.getByText('Could not read history:')

    await page.goto(`${base}/#/metrics`)
    await expect.poll(() => metrics.parked()).toBe(1)
    await expect(readingHistory).toBeVisible()

    // The first read asks for the resolution the screen opens on; the chip asks for another, and
    // those two windows are what tell the replaced read from its replacement in the browser's
    // own events rather than by the order they happen to arrive in.
    const withdrawn = page.waitForEvent('requestfailed', {
      predicate: (request) =>
        request.url().includes('/api/v1/metrics?') && request.url().includes('resolution=minute'),
      timeout: 10_000,
    })
    const superseding = page.waitForRequest(
      (request) =>
        request.url().includes('/api/v1/metrics?') && request.url().includes('resolution=daily'),
    )
    await page.getByRole('button', { name: 'daily', exact: true }).click()

    // The first read really was aborted rather than merely left outstanding, and the second was
    // asked for, so the two parked below are the replaced answer and its replacement.
    expect((await withdrawn).failure()?.errorText).toContain('ABORTED')
    await superseding

    // Both are at the gate now. The replaced answer can only reach this screen here, with the
    // read that replaced it still outstanding, and an aborted read treated as a failure would
    // take the waiting line's place with an error the service never reported.
    await expect.poll(() => metrics.parked()).toBe(2)
    await expect(readingHistory).toBeVisible()
    await expect(historyError).toHaveCount(0)

    release()

    // The answer the screen asked for last is the one it draws: a daily window this young store
    // has no rows for, said plainly rather than as a read that failed.
    await expect(page.getByText('No data in this window.')).toBeVisible()
    await expect(readingHistory).toHaveCount(0)
    await expect(historyError).toHaveCount(0)
    await expect(page.getByText('History is unavailable:')).toHaveCount(0)
  })

  test('the metrics screen says when no queue has been sampled', async ({ page }) => {
    // The service samples the queues it is configured with, so a store with none is dressed:
    // every health answer comes back with an empty depth list, which is what the screen reads
    // to decide it has nothing to chart. The lines it draws then are its own.
    await readHealth(page, `${base}/#/metrics`)
    const health = await dress(page, '**/api/v1/health')
    health.answer({
      kind: 'report',
      edit: (body) => ({ ...body, queues: { ...body.queues, depths: [] } }),
    })

    const nothingYet = page.getByText('No queue has been sampled yet, so there is no history to chart.')
    const queueChoice = page.getByLabel('Queue')

    // The next poll carries the dressed answer: the screen says there is nothing to chart and
    // offers no queue to choose, rather than charting an empty window for a queue nobody named.
    await expect(nothingYet).toBeVisible()
    await expect(queueChoice).toBeDisabled()
    await expect(queueChoice.locator('option:checked')).toHaveText('none sampled')

    // A real answer again puts the queues back, and the line goes with the state it described.
    health.answer({ kind: 'through' })
    await expect(nothingYet).toHaveCount(0)
    await expect(queueChoice).toBeEnabled()
  })

  test('the supervisor ratios read singular for a lone worker and plural for a pool', async ({ page }) => {
    // Two supervisors on purpose: one worker on the queue the jobs run through, two on the
    // idle one. The Overview then aggregates a pool of three, while the workers screen keeps
    // the ratios apart and words each one for its own size.
    const report = await readHealth(page, `${base}/`)
    const supervisors = report.supervisors ?? []
    expect(supervisors).toHaveLength(3)
    expect(supervisors.map((supervisor) => supervisor.desired).sort()).toEqual([1, 1, 2])
    const running = supervisors.reduce((sum, supervisor) => sum + supervisor.running, 0)
    const desired = supervisors.reduce((sum, supervisor) => sum + supervisor.desired, 0)

    // The tally and the ratio it leads into are one sentence, worded by the same helper. It
    // grows a suffix when a worker has crashed or is crash looping, so the ratio is read out
    // of the sentence rather than required to be the whole of it. The panel and the paragraph
    // it holds are found by their own hooks rather than by their styling classes, so restyling
    // either one does not take the smoke with it.
    const sentence = page.locator('.overview__workers').locator('.panel__summary')
    await expect(sentence).toContainText(
      `3 supervisors, ${running} of ${countNoun(desired, 'worker')} running`,
    )

    // Each supervisor's own header on the workers screen repeats its ratio, with its own
    // crashed and escalated suffixes behind it. Both spellings have to be on the page.
    await page.goto(`${base}/#/workers`)
    const ratios: string[] = []
    for (const supervisor of supervisors) {
      const ratio = `${supervisor.running} of ${countNoun(supervisor.desired, 'worker')} running`
      ratios.push(ratio)
      await expect(page.getByRole('heading').filter({ hasText: supervisor.id })).toContainText(ratio)
    }
    expect(ratios).toContain('1 of 1 worker running')
    expect(ratios).toContain('2 of 2 workers running')
  })

  test('the workers screen lists every worker the supervisors started', async ({ page }) => {
    const report = await readHealth(page, `${base}/#/workers`)
    const supervisors = report.supervisors ?? []
    expect(supervisors).toHaveLength(3)
    const workers = supervisors.flatMap((supervisor) => supervisor.workers ?? [])
    // Two on the idle queue, one on the queue the jobs run through, one on the crashy one.
    expect(workers).toHaveLength(4)

    // One row per process, across both supervisors' tables.
    await expect(page.locator('tbody tr')).toHaveCount(workers.length)

    // Every cell is the report's own field, so a row shows the process the supervisor is
    // running rather than a placeholder that merely looks like one.
    for (const worker of workers) {
      const row = page.getByRole('row', { name: new RegExp(worker.uuid) })
      await expect(row.getByRole('cell')).toHaveText([
        worker.uuid,
        worker.queue,
        String(worker.pid),
        stateCell(worker),
        String(worker.restarts),
        String(worker.last_exit_code) + (worker.last_exit_reason ? ` ${worker.last_exit_reason}` : ''),
        // The last cell is the control rather than a field, so it carries the button's label.
        'Restart',
      ])
    }
  })

  test('a supervisor with no workers says so instead of an empty table', async ({ page }) => {
    // Every worker is up, so a supervisor with none is a state the service does not reach on its
    // own: the report is dressed with one supervisor's worker list emptied, which is what a
    // supervisor that has not started its pool yet hands the page. Which supervisor that is is
    // read from the report, by the queue its worker runs, rather than assumed from the config.
    const report = (await getJSON(`${base}/api/v1/health`)) as HealthReport
    const supervisors = report.supervisors ?? []
    const idle = supervisors.find((supervisor) =>
      (supervisor.workers ?? []).some((worker) => worker.queue === extraQueue),
    )
    if (idle === undefined) {
      throw new Error(`the report does not list a worker on the ${extraQueue} queue`)
    }
    const idleWorkers = (idle.workers ?? []).length

    const health = await dress(page, '**/api/v1/health')
    health.answer({
      kind: 'report',
      edit: (body) => ({
        ...body,
        supervisors: (body.supervisors ?? []).map((supervisor) =>
          supervisor.id === idle.id ? { ...supervisor, workers: [] } : supervisor,
        ),
      }),
    })

    await page.goto(`${base}/#/workers`)
    await expect(page.getByRole('heading', { name: 'Workers', exact: true })).toBeVisible()

    // The line belongs to the emptied supervisor and stands in place of its table: the section
    // is found by its own hook, and only the heading picks it out of the three.
    const section = page.locator('.workers__supervisor', {
      has: page.getByRole('heading').filter({ hasText: idle.id }),
    })
    await expect(section.getByText('This supervisor has no workers yet.')).toBeVisible()
    await expect(section.locator('tbody tr')).toHaveCount(0)

    // The other supervisors still list theirs, so the empty state is one report's rather than
    // the screen's: the rows drawn are every worker minus the emptied supervisor's own.
    const rows = supervisors.reduce((sum, supervisor) => sum + (supervisor.workers ?? []).length, 0)
    await expect(page.locator('tbody tr')).toHaveCount(rows - idleWorkers)
  })

  test('the workers screen says when no supervisor has reported', async ({ page }) => {
    // The service always reports the supervisors it starts, so their absence only comes from the
    // answer: the report is dressed with none, which is what a service with no supervisors would
    // hand the page. Nothing is drawn in their place but the line that says so.
    const health = await dress(page, '**/api/v1/health')
    health.answer({ kind: 'report', edit: (body) => ({ ...body, supervisors: [] }) })

    await page.goto(`${base}/#/workers`)
    await expect(page.getByRole('heading', { name: 'Workers', exact: true })).toBeVisible()
    await expect(page.getByText('No supervisor has reported yet.')).toBeVisible()
    await expect(page.locator('.workers__supervisor')).toHaveCount(0)
    await expect(page.locator('tbody tr')).toHaveCount(0)
  })

  test('the queues screen shows the depth it inspected for each queue', async ({ page }) => {
    const report = await readHealth(page, `${base}/#/queues`)
    const depths = report.queues.depths ?? []
    // Both configured queues are sampled, not only the one that carried the jobs.
    expect(depths.map((depth) => depth.queue).sort()).toEqual([crashyQueue, extraQueue, queue].sort())

    await expect(page.getByRole('heading', { name: 'Queues' })).toBeVisible()
    await expect(page.locator('tbody tr')).toHaveCount(depths.length)

    // The counts are the driver's own numbers. The age is formatted by the page from the
    // browser's clock, so only the shape of it is asserted here.
    const oldest = /^(?:unknown|just now|\d+[sm]|\d+h \d+m|\d+d(?: \d+h)?)(?: — .*)?$/
    for (const depth of depths) {
      const row = page
        .getByRole('row')
        .filter({ has: page.getByRole('cell', { name: depth.queue, exact: true }) })
      await expect(row.getByRole('cell')).toHaveText([
        depth.queue,
        numberCell(depth.pending),
        numberCell(depth.reserved),
        numberCell(depth.delayed),
        oldest,
      ])
    }
  })

  test('the queues and metrics screens draw what the descriptor reported', async ({ page }) => {
    // The reasons these two screens are withheld name a schema and a missing event, and the card
    // is the only place their numbers are shown. Pinned here: one term per fact in the order the
    // card reads, the shape of each value, and that the second screen draws the same document.
    await page.goto(`${base}/#/queues`)
    await expect(page.getByRole('heading', { name: 'Queues', exact: true })).toBeVisible()

    const card = page.getByRole('region', { name: 'Descriptor' })
    await expect(card.getByRole('term')).toHaveText([
      'PHP',
      'Laravel',
      'Events',
      'Payloads read',
      'Payloads emitted',
    ])

    // The values are the fixture's own answer, so only their shape is asserted: a pinned version
    // would fail on the next composer update. The events are the shortened names the card draws.
    const facts = await card.getByRole('definition').allInnerTexts()
    expect(facts).toHaveLength(5)
    const version = /^\d+\.\d+/
    const payloads = /^inspect \d+, failed jobs \d+$/
    expect(facts[0]).toMatch(version)
    expect(facts[1]).toMatch(version)
    expect(facts[2]).toContain('JobProcessed')
    expect(facts[3]).toMatch(payloads)
    expect(facts[4]).toMatch(payloads)

    await page.goto(`${base}/#/metrics`)
    await expect(page.getByRole('heading', { name: 'Metrics', exact: true })).toBeVisible()
    await expect(card.getByRole('definition')).toHaveText(facts)
  })

  test('a descriptor whose payload schemas disagree says so in the card', async ({ page }) => {
    // The fixture emits what this service reads, so a disagreement is a state only the answer can
    // reach: the capabilities read is dressed with the application emitting the next schema of
    // each payload, and the card is read for the badge and the sentence that names both sides.
    const descriptor = (await getJSON(`${base}/api/v1/capabilities`)) as Descriptor
    const reads = descriptor.payload_schemas
    if (reads === undefined) {
      throw new Error('the descriptor does not publish the payload schemas this service reads')
    }
    const emits = { inspect: reads.inspect + 1, failed_jobs: reads.failed_jobs + 2 }

    const capabilities = await dress(page, '**/api/v1/capabilities')
    capabilities.answer({
      kind: 'descriptor',
      edit: (body) => ({ ...body, application_payload_schemas: emits }),
    })

    await page.goto(`${base}/#/workers`)
    await expect(page.getByRole('heading', { name: 'Workers', exact: true })).toBeVisible()

    const card = page.getByRole('region', { name: 'Descriptor' })
    const facts = card.getByRole('definition')
    // The side this service reads is drawn as published; the emitted side carries the application's
    // own numbers and the badge that says they are not the same.
    await expect(facts.nth(3)).toHaveText(`inspect ${reads.inspect}, failed jobs ${reads.failed_jobs}`)
    await expect(facts.nth(4)).toContainText(
      `inspect ${emits.inspect}, failed jobs ${emits.failed_jobs}`,
    )
    await expect(facts.nth(4).getByText('mismatch', { exact: true })).toBeVisible()

    // One clause per payload, each naming both sides. The notice is a status so a screen reader
    // hears it when the dressed read lands rather than on the next visit.
    await expect(card.getByRole('status')).toHaveText(
      `Payload schema mismatch: inspect: this service reads ${reads.inspect}, the application emits ` +
        `${emits.inspect}; failed jobs: this service reads ${reads.failed_jobs}, the application ` +
        `emits ${emits.failed_jobs}.`,
    )
  })

  test('a job row opens the detail its payload describes', async ({ page }) => {
    const payload = await readJobs(page, `${base}/#/jobs`)
    const job = payload.jobs.find((candidate) => candidate.class === 'App\\Jobs\\RecordMarker')
    if (job === undefined) {
      throw new Error('the jobs page was not given the attempt the worker ran')
    }

    await expect(page.getByRole('heading', { name: 'Jobs' })).toBeVisible()

    // The finish time is the cell's own text, formatted by the browser with the page's own
    // options, so the row is found by what the payload says rather than by its position: an
    // attempt that lands while the smoke runs shifts the rows but not this one's finish.
    const finished = await page.evaluate(
      (finishedAt) =>
        new Date(finishedAt).toLocaleString(undefined, {
          year: 'numeric',
          month: 'short',
          day: 'numeric',
          hour: '2-digit',
          minute: '2-digit',
          second: '2-digit',
        }),
      job.finished_at,
    )
    const row = page
      .getByRole('row')
      .filter({ has: page.getByRole('cell', { name: job.class, exact: true }) })
      .filter({ has: page.getByRole('cell', { name: finished, exact: true }) })
    await expect(row).toHaveCount(1)

    // The pane is opened from the row itself, so the detail is the one that row describes.
    await row.getByRole('button', { name: 'details' }).click()

    // Every field is the attempt's own value, in the order the pane lists them.
    const detail = page.locator('.jobs__detail')
    await expect(detail).toBeVisible()
    await expect(detail.getByRole('heading', { name: job.class, exact: true })).toBeVisible()
    await expect(detail.locator('dd')).toHaveText([
      job.outcome,
      job.queue,
      String(job.attempts),
      durationText(job.duration_ms),
      finished,
      job.uuid === '' ? 'none published' : job.uuid,
      job.job_id,
      job.id,
    ])

    // A processed attempt threw nothing, and the pane says so rather than naming an
    // exception it does not have.
    await expect(detail).toContainText('No exception was recorded for this attempt.')

    // Close belongs to the pane, not the page: the detail goes away and the table that
    // described it stays, still listing the row the payload named.
    await detail.getByRole('button', { name: 'close' }).click()
    await expect(detail).toHaveCount(0)
    await expect(row).toBeVisible()
  })

  test('a filter that matches no attempt says so instead of drawing an empty table', async ({ page }) => {
    // The page opens on every attempt; the extra queue's worker has run none, so filtering to it
    // is a question with an empty answer rather than a screen that has not been read yet. The
    // answer is read for itself before the line is, so an empty page and an empty screen are not
    // mistaken for one another.
    await page.goto(`${base}/#/jobs`)
    await expect(page.getByRole('heading', { name: 'Jobs', exact: true })).toBeVisible()
    await expect(page.locator('tbody tr').first()).toBeVisible()

    const payload = await answered<JobsPayload>(
      page,
      (candidate) =>
        candidate.url().includes('/api/v1/jobs?') &&
        candidate.url().includes(`queue=${extraQueue}`) &&
        candidate.ok(),
      () => page.getByLabel('Queue').selectOption(extraQueue),
    )
    expect(payload.jobs).toHaveLength(0)

    // The line is the table's answer to that empty page, not a failure and not a table with no
    // rows in it: no header row, no body row.
    await expect(page.getByText('No attempts match this filter.')).toBeVisible()
    await expect(page.locator('tbody tr')).toHaveCount(0)
    await expect(page.locator('thead')).toHaveCount(0)
    await expect(page.getByText('Could not read job history:')).toHaveCount(0)
    await expect(page.getByText('Job history is unavailable:')).toHaveCount(0)
  })

  test('the failed page renders the record with the exception it threw', async ({ page }) => {
    // The row is the application's own failed record, read through the failer rather than from
    // the attempt history: the class comes from the payload and the exception is the redacted
    // first line without the file and line PHP appends.
    await page.goto(`${base}/#/failed`)

    await expect(page.getByRole('heading', { name: 'Failed jobs' })).toBeVisible()
    await expect(page.getByRole('cell', { name: 'App\\Jobs\\AlwaysFails', exact: true })).toBeVisible()
    await expect(
      page.getByRole('cell', { name: 'RuntimeException: the acceptance fixture always fails' }),
    ).toBeVisible()
  })

  test('the failed screen says when the application cannot list its store', async ({ page }) => {
    // Unlike history, this read can fail on the application rather than on the metrics
    // database: a 503 means the service would not serve the list — the store could not be
    // listed, or the application's answer withholds it — and any other status is the failure the
    // page was answered with. The 503 carries the service's sentence, which is the half a screen
    // could quietly replace with a guess about the failed store.
    const refusal = 'the application\'s failed-list command emits schema 2; this GoHorizon reads schema 1'
    const failed = await dress(page, '**/api/v1/failed*')
    failed.answer({ kind: 'status', status: 503, reason: refusal })

    const unavailable = page.getByText('Failed jobs are unavailable:')
    const failure = page.getByText('Could not read failed jobs: /api/v1/failed returned 500')

    await page.goto(`${base}/#/failed`)
    await expect(unavailable).toBeVisible()
    await expect(page.getByText(refusal)).toBeVisible()
    await expect(failure).toHaveCount(0)
    await expect(page.getByText('No failed jobs are stored by the application.')).toHaveCount(0)

    // Any other status is a failed read, and the line carries the status the page was answered
    // with. This screen does not poll, so it is left and re-entered rather than waited on.
    failed.answer({ kind: 'status', status: 500 })
    await page.getByRole('link', { name: 'Overview', exact: true }).click()
    await page.getByRole('link', { name: 'Failed', exact: true }).click()
    await expect(failure).toBeVisible()
    await expect(unavailable).toHaveCount(0)
    await expect(page.getByText(refusal)).toHaveCount(0)

    // A read that answers again clears the line and draws the records it can now see.
    failed.answer({ kind: 'through' })
    await page.getByRole('link', { name: 'Overview', exact: true }).click()
    await page.getByRole('link', { name: 'Failed', exact: true }).click()
    await expect(failure).toHaveCount(0)
    await expect(unavailable).toHaveCount(0)
    await expect(page.getByRole('cell', { name: 'App\\Jobs\\AlwaysFails', exact: true })).toBeVisible()
  })

  test('the metrics chart draws the attempts in the minute they ran', async ({ page }) => {
    const history = await readHistory(page, `${base}/#/metrics`, queue)

    await expect(page.getByRole('heading', { name: 'Metrics' })).toBeVisible()
    await expect(page.getByLabel('Queue')).toHaveValue(queue)
    await expect(page.getByRole('button', { name: 'minute' })).toHaveAttribute('aria-pressed', 'true')

    // One processed attempt and one failed one, and nothing else in the window: the store is
    // fresh for every run, so any third attempt would mean a job ran twice.
    const total = history.buckets.reduce((sum, bucket) => sum + attemptCount(bucket), 0)
    expect(total).toBe(2)

    // The chart names that total twice: in the figure's accessible name, and in its caption,
    // which sits in the figcaption beside the plot rather than in the svg, so it is read from
    // the page instead of from the image.
    const outcomes = page.getByRole('img', { name: new RegExp(`, ${countNoun(total, 'job')}$`) })
    await expect(outcomes).toBeVisible()
    await expect(page.locator('.outcome-chart__total')).toHaveText(countNoun(total, 'job'))

    // The label at the top of the plot is the scale the columns are drawn against, so it is the
    // tallest column rather than the window's two attempts: a run that straddles a minute
    // boundary draws each attempt in its own minute, and neither column is worth 2.
    const tallest = Math.max(1, ...history.buckets.map(attemptCount))
    await expect(outcomes.locator('.outcome-chart__scale')).toHaveText(countNoun(tallest, 'job'))

    // The column is named by the minute the failure landed in, formatted by the page itself,
    // so this still asserts the right bucket when a run straddles a minute boundary.
    const minute = await page.evaluate(
      (finishedAt) =>
        new Date(finishedAt).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' }),
      failedAt,
    )
    await expect(page.locator('svg rect', { hasText: `${minute} — failed: 1` })).toBeVisible()
  })

  test('a daily window is empty, and the chip says which resolution is drawn', async ({ page }) => {
    await page.goto(`${base}/#/metrics`)
    // Two queues are configured now, so the window under test is chosen rather than assumed.
    await page.getByLabel('Queue').selectOption(queue)
    await expect(page.getByLabel('Queue')).toHaveValue(queue)

    // Nothing is folded into the daily table until an hour has closed, so a store this young
    // has no daily rows: the page has to say that rather than draw a flat line at zero.
    await page.getByRole('button', { name: 'daily' }).click()

    await expect(page.getByRole('button', { name: 'daily' })).toHaveAttribute('aria-pressed', 'true')
    await expect(page.getByRole('button', { name: 'minute' })).toHaveAttribute('aria-pressed', 'false')
    await expect(page.getByText('No data in this window.')).toBeVisible()
  })

  test('the metrics screen draws the average duration the store returned', async ({ page }) => {
    const history = await readHistory(page, `${base}/#/metrics`, queue)

    // The failure is the attempt this smoke knows the time of, so its bucket is the one that
    // has to carry a duration column.
    const finishedAt = Date.parse(failedAt) / 1000
    const step = { minute: 60, hourly: 3600, daily: 86400 }[history.resolution]
    const bucket = history.buckets.find((entry) => {
      const start = Date.parse(entry.start) / 1000
      return start <= finishedAt && finishedAt < start + step
    })
    if (bucket === undefined) {
      throw new Error('the window the page charted does not hold the failed attempt')
    }

    const average = averageMs(bucket)
    const label = await page.evaluate(
      (start) =>
        new Date(start * 1000).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' }),
      Date.parse(bucket.start) / 1000,
    )

    const durationChart = page.getByRole('img', { name: /Average duration per attempt/ })
    await expect(durationChart).toBeVisible()

    // The label at the top of the plot is what a full-height column is worth: the slowest
    // average in the window, which is the bucket's own average and not the scale's floor.
    const peak = Math.max(0, ...history.buckets.map(averageMs))
    await expect(durationChart.locator('.duration-chart__scale')).toHaveText(`${peak} ms`)
    // Counted rather than required visible: a job that finished in under a millisecond is a
    // zero-height column, and this assertion is about the number it labels.
    await expect(
      durationChart.locator('rect', { hasText: `${label} — average ${average} ms` }),
    ).toHaveCount(1)
  })

  test('an operator retries a failed job and the retry is recorded', async ({ page }) => {
    // The failing attempt the setup dispatched is the one retried, so the job has to be one the
    // application still stores — which is why the fixture keeps failed jobs in its own file
    // rather than discarding them.
    const failed = await waitForJob(
      'still list the failed attempt',
      `queue=${queue}&outcome=failed`,
      (job) => job.class === 'App\\Jobs\\AlwaysFails',
    )
    if (failed.uuid === undefined || failed.uuid === '') {
      throw new Error('the failed attempt carries no uuid to retry')
    }

    const token = await csrfToken(page)
    const before = auditLines().length

    // The request carries the browser's session cookie and the token from its jar: the two
    // things the endpoint asks for, presented by the browser rather than borrowed here.
    const response = await page.request.post(`${base}/api/v1/failed/${failed.uuid}/retry`, {
      headers: { 'X-CSRF-Token': token },
    })
    expect(response.status()).toBe(202)
    expect(await response.json()).toEqual({ job: failed.uuid, queue })

    // The application forgot the failed record and pushed the payload back, so the worker ran
    // the job again. It fails every time, which is what makes the proof readable: the same
    // identity gains an attempt newer than the one that was retried.
    await waitFor('run the retried job', async () => {
      const jobs = await recordedJobs(`queue=${queue}&outcome=failed`)
      return jobs.some(
        (job) => job.uuid === failed.uuid && job.finished_at !== failed.finished_at,
      )
    })

    // The record is the one durable trace the action leaves, read from the service log where an
    // operator would find it.
    await waitFor('write the retry audit record', async () => auditLines().length >= before + 1)
    const record = auditLines()
      .slice(before)
      .find((line) => line.action === 'failed-job-retry')
    expect(record).toMatchObject({
      action: 'failed-job-retry',
      outcome: 'allowed',
      user: smokeUser,
      role: 'operator',
      detail: `queue ${queue}`,
    })
    expect(record?.address).toBe('127.0.0.1')
  })

  test('an operator retries and deletes a failed job from its detail panel', async ({ page }) => {
    // The panel is the row's own view and it prints the uuid the two actions take, so the case
    // opens it from the newest failed attempt and checks it describes the attempt the API lists.
    const newest = (await recordedJobs(`queue=${queue}&outcome=failed&limit=1`))[0]
    if (newest?.uuid === undefined || newest.uuid === '') {
      throw new Error('the failed history lists no attempt with a uuid')
    }

    await page.goto(`${base}/#/failed`)
    const detail = page.locator('.jobs__detail')
    await page.getByRole('button', { name: 'details' }).first().click()
    await expect(detail).toBeVisible()
    // The panel prints the uuid twice — as the UUID and as the job id the recorder stores — so
    // the first of the two is what is read here.
    await expect(detail.getByText(newest.uuid, { exact: true }).first()).toBeVisible()

    // Retrying from the panel is an operator's press rather than this file's request: the page
    // echoes the token its own jar holds, which is the half a direct call here would supply.
    const attempts = (await recordedJobs(`queue=${queue}&outcome=failed&limit=10`)).filter(
      (job) => job.uuid === newest.uuid,
    ).length
    const before = auditLines().length

    // The panel re-reads the store after acting, so the next GET is part of the answer: waiting
    // for it is how this case knows the table was rebuilt rather than left describing a record
    // the application has already taken back.
    const retryReread = page.waitForResponse(
      (response) => response.url().includes('/api/v1/failed') && response.request().method() === 'GET',
    )

    await detail.getByRole('button', { name: 'Retry', exact: true }).click()
    await expect(detail.getByText(`queued again on ${queue}`)).toBeVisible()
    expect((await retryReread).ok()).toBe(true)

    // The application forgot the failed record and pushed the payload back, so the worker runs
    // the job again; it fails every time, so the same uuid gains an attempt.
    await waitFor(
      'run the job the panel retried',
      async () =>
        (await recordedJobs(`queue=${queue}&outcome=failed&limit=10`)).filter(
          (job) => job.uuid === newest.uuid,
        ).length > attempts,
    )

    await waitFor('write the retry audit record', async () =>
      auditLines()
        .slice(before)
        .some((line) => line.action === 'failed-job-retry' && line.outcome === 'allowed'),
    )
    const retried = auditLines()
      .slice(before)
      .find((line) => line.action === 'failed-job-retry')
    expect(retried).toMatchObject({
      action: 'failed-job-retry',
      outcome: 'allowed',
      user: smokeUser,
      role: 'operator',
      detail: `queue ${queue}`,
    })

    // The attempt the retried run left behind is the newest row, so the panel describes it:
    // deleting needs a record the application still stores, and this is the one it just wrote.
    // The reload re-reads the table, because the attempt landed after the first read.
    await page.reload()
    await page.getByRole('button', { name: 'details' }).first().click()
    await expect(detail.getByText(newest.uuid, { exact: true }).first()).toBeVisible()

    const beforeDelete = auditLines().length

    // Delete asks first, naming the record it would remove, and the question alone asks the
    // application for nothing: no audit record is written until the second press.
    const confirm = detail.getByRole('group', { name: 'Confirm delete' })
    await detail.getByRole('button', { name: 'Delete', exact: true }).click()
    await expect(confirm).toBeVisible()
    await expect(
      confirm.getByText(`Delete the failed record of App\\Jobs\\AlwaysFails on ${queue}?`),
    ).toBeVisible()
    expect(auditLines().length).toBe(beforeDelete)

    // Backing out leaves the record and the controls exactly where they were.
    await confirm.getByRole('button', { name: 'Cancel', exact: true }).click()
    await expect(confirm).toHaveCount(0)
    await expect(detail.getByRole('button', { name: 'Delete', exact: true })).toBeEnabled()
    expect(auditLines().length).toBe(beforeDelete)

    const deleteReread = page.waitForResponse(
      (response) => response.url().includes('/api/v1/failed') && response.request().method() === 'GET',
    )
    await detail.getByRole('button', { name: 'Delete', exact: true }).click()
    await confirm.getByRole('button', { name: 'Delete now', exact: true }).click()
    await expect(detail.getByText(`deleted from ${queue}`)).toBeVisible()
    await deleteReread
    // The record is gone, so the controls go quiet rather than asking again.
    await expect(detail.getByRole('button', { name: 'Delete', exact: true })).toBeDisabled()
    // And it does not stay on screen: the table was re-read and no longer lists it, without a
    // reload. This store holds only the record the two operator cases acted on.
    await expect(page.getByText('No failed jobs are stored by the application.')).toBeVisible()
    await expect(page.getByRole('button', { name: 'details' })).toHaveCount(0)

    await waitFor('write the delete audit record', async () =>
      auditLines()
        .slice(beforeDelete)
        .some((line) => line.action === 'failed-job-delete' && line.outcome === 'allowed'),
    )
    const deleted = auditLines()
      .slice(beforeDelete)
      .find((line) => line.action === 'failed-job-delete')
    expect(deleted).toMatchObject({
      action: 'failed-job-delete',
      outcome: 'allowed',
      user: smokeUser,
      role: 'operator',
      detail: `queue ${queue}`,
    })
  })

  test('a viewer is refused a retry and a delete with the service wording', async ({ page, context }) => {
    // Both controls are drawn for anyone signed in and the two routes gate the call, so a
    // viewer's press comes back refused: the panel has to repeat the service's wording in place
    // of the notice a success would leave, and neither control goes quiet over it.
    //
    // The operator cases before this one end by deleting the record they opened, and the store
    // now lives in the application rather than in a history GoHorizon keeps, so this case makes
    // a failed record of its own. A refusal does not care which record it is.
    dispatch(php, 'fail')
    await waitFor('store a failed job for the viewer case', async () => {
      const store = (await getJSON(`${base}/api/v1/failed?limit=50`)) as FailedJobsPayload
      return store.failed_jobs.some((job) => job.job === 'App\\Jobs\\AlwaysFails')
    })

    await signInAs(page, context, base, viewerUser)

    // The panel acts on the record the screen lists first, which is the row a person would
    // open; which record that is does not matter to a refusal.
    await page.goto(`${base}/#/failed`)
    const detail = page.locator('.jobs__detail')
    await page.getByRole('button', { name: 'details' }).first().click()
    await expect(detail).toBeVisible()

    // `operator role required` is the wording the routes' minimum produces. A retry the
    // application took would have said the attempt was queued and a delete that it was gone,
    // and either answer would have quietened both controls; a refusal leaves them offered.
    const retry = detail.getByRole('button', { name: 'Retry', exact: true })
    await retry.click()
    await expect(detail.getByRole('alert')).toHaveText('operator role required')
    await expect(detail.getByText(`queued again on ${queue}`)).toHaveCount(0)
    await expect(retry).toBeEnabled()

    // A viewer sees the same confirmation, because it is the panel's question and not the
    // route's; the refusal comes from the press that answers it.
    const remove = detail.getByRole('button', { name: 'Delete', exact: true })
    await remove.click()
    await detail
      .getByRole('group', { name: 'Confirm delete' })
      .getByRole('button', { name: 'Delete now', exact: true })
      .click()
    await expect(detail.getByRole('alert')).toHaveText('operator role required')
    await expect(detail.getByText(`deleted from ${queue}`)).toHaveCount(0)
    await expect(remove).toBeEnabled()
  })

  test('a crash-looping worker is named on both supervisor lines', async ({ page }) => {
    // Nothing in the fixture kills its worker, so this case is the crash: a SIGKILL is a
    // crash to the supervisor, which replaces the worker with a growing backoff. Three of
    // those in a row cross its crash-loop threshold. The counts are polled rather than slept
    // through, and the last crash leaves a four-second window for the page to fetch in.
    test.setTimeout(180_000)
    for (let crashes = 0; crashes < 3; ) {
      const victim = await waitForCrashyWorker(
        'report a worker that can be killed',
        (worker) => worker.pid > 0 && worker.state === 'running',
      )
      if (!killWorker(victim.pid)) {
        // A reap won the race: the supervisor is already replacing it, so this kill is not
        // one of the three, and the replacement is what the next pass targets.
        await waitForCrashyWorker(
          'replace a worker that was already gone',
          (worker) => worker.pid !== victim.pid,
        )
        continue
      }
      await waitForCrashyWorker(
        'record the crash',
        (worker) => worker.state === 'crashed' || worker.pid !== victim.pid,
      )
      crashes++
    }

    const looping = await waitForCrashyWorker('be flagged crash looping', (worker) => worker.crash_looping)
    // A crashed slot is what the sentence counts in `crashed`; the streak is what it counts
    // in `crash looping`. Both are on the page together for the length of the backoff.
    expect(looping.state).toBe('crashed')

    // One fetch feeds both screens: the hash navigation re-renders the report this smoke
    // captured, so the sentence, the header and the row are all read out of that payload
    // rather than out of a state the test hoped was still there.
    const looped = await readHealth(page, `${base}/`)
    const loopedSupervisors = looped.supervisors ?? []
    const loopedCrashy = loopedSupervisors.find((supervisor) => supervisor.id === crashy)
    const loopedWorker = loopedCrashy?.workers?.[0]
    if (loopedCrashy === undefined || loopedWorker === undefined) {
      throw new Error(`the report does not list the ${crashy} supervisor's worker`)
    }
    expect(loopedCrashy.crashed).toBe(1)
    expect(loopedWorker.crash_looping).toBe(true)

    const running = loopedSupervisors.reduce((sum, supervisor) => sum + supervisor.running, 0)
    const desired = loopedSupervisors.reduce((sum, supervisor) => sum + supervisor.desired, 0)
    const sentence = page.locator('.overview__workers').locator('.panel__summary')
    await expect(sentence).toHaveText(
      `${countNoun(loopedSupervisors.length, 'supervisor')}, ${running} of ${countNoun(desired, 'worker')} running, 1 crashed, 1 crash looping.`,
    )

    // The crashing supervisor's own header repeats the suffix, and its worker's row carries
    // the badge of its own: the header is the tally, the state cell is that worker's flag.
    await page.goto(`${base}/#/workers`)
    await expect(page.getByRole('heading').filter({ hasText: crashy })).toHaveText(
      `${crashy} ${loopedCrashy.running} of ${countNoun(loopedCrashy.desired, 'worker')} running, 1 crashed`,
    )
    // The section is found by its own hook; the heading only picks the crashing supervisor out
    // of the three, so a restyled panel keeps the badge assertion where it belongs.
    const crashySection = page.locator('.workers__supervisor', {
      has: page.getByRole('heading').filter({ hasText: crashy }),
    })
    const badge = crashySection.getByText('crash looping', { exact: true })
    await expect(badge).toHaveCount(1)
    // Exactly one row wears it, and it is the row whose state and badge the report gave.
    await expect(crashySection.locator('tbody tr td').nth(3)).toHaveText(stateCell(loopedWorker))

    // The flag belongs to the streak, and the streak ends only once a replacement outlives
    // the supervisor's stable window. Nothing sleeps for it: this waits until the report
    // itself says the flag is gone.
    await waitFor(
      'clear the crash loop after a stable run',
      async () => {
        const worker = await crashyWorker()
        return worker !== undefined && worker.state === 'running' && !worker.crash_looping
      },
      90_000,
    )

    const cleared = await readHealth(page, `${base}/`)
    const steady = cleared.supervisors ?? []
    const steadyCrashy = steady.find((supervisor) => supervisor.id === crashy)
    if (steadyCrashy === undefined) {
      throw new Error(`the report does not list the ${crashy} supervisor`)
    }
    expect(steadyCrashy.crashed).toBe(0)
    const steadyWorker = steadyCrashy.workers?.[0]
    if (steadyWorker === undefined) {
      throw new Error(`the report does not list the ${crashy} supervisor's worker`)
    }
    expect(steadyWorker.crash_looping).toBe(false)

    // A healthy supervisor carries neither suffix, and the sentence is exactly the ratio again.
    const steadyRunning = steady.reduce((sum, supervisor) => sum + supervisor.running, 0)
    const steadyDesired = steady.reduce((sum, supervisor) => sum + supervisor.desired, 0)
    await expect(sentence).toHaveText(
      `3 supervisors, ${steadyRunning} of ${countNoun(steadyDesired, 'worker')} running.`,
    )
    await page.goto(`${base}/#/workers`)
    await expect(page.getByRole('heading').filter({ hasText: crashy })).toHaveText(
      `${crashy} ${steadyCrashy.running} of ${countNoun(steadyCrashy.desired, 'worker')} running`,
    )

    // The badge was the streak's, so it leaves with it: on the row it was asserted on there is
    // no badge left, and the state cell is the bare state the report now gives, with nothing
    // appended to it.
    const steadyRow = page.getByRole('row', { name: new RegExp(steadyWorker.uuid) })
    await expect(steadyRow.getByText('crash looping', { exact: true })).toHaveCount(0)
    await expect(steadyRow.getByRole('cell').nth(3)).toHaveText(steadyWorker.state)
  })

  test('an application that cannot answer the capabilities probe leaves both screens read-only', async ({ page }) => {
    // The second deployment's PHP refuses `gohorizon:capabilities`, so what this service
    // publishes is its own unavailable answer: no descriptor fields, every operation withheld,
    // and the reason the probe gave. The descriptor is a startup snapshot, which is why the
    // state is a second service rather than a restart of the one every other case reads.
    // The session the hook left on the context is a signed token under the key both
    // deployments share, so this one opens signed in as the same operator without a second
    // sign-in.
    await page.goto(nocapsBase)
    await expect(page.getByRole('heading', { name: 'Overview', exact: true })).toBeVisible()

    const described = await page.request.get(`${nocapsBase}/api/v1/capabilities`)
    expect(described.status()).toBe(200)
    const capabilities = (await described.json()) as {
      available: boolean
      error?: string
      operations: Record<string, boolean>
    }
    expect(capabilities.available).toBe(false)
    expect(capabilities.error).toContain(nocapsReason)
    // Every control is withheld, restart included: the deployment is read-only until the
    // package is repaired, so no screen offers an action beside the unexplained failure. The
    // native operations are withheld too, but for their own reason: this deployment runs no
    // native pipeline (docs/adr/0017).
    expect(capabilities.operations).toEqual({
      inspect_queues: false,
      telemetry: false,
      failed_jobs_list: false,
      failed_job_retry: false,
      failed_job_delete: false,
      restart_workers: false,
      native_job_list: false,
      native_job_requeue: false,
      native_job_purge: false,
    })

    // The reason is the service's own wording, and it is what both screens must carry, in front
    // of the age the descriptor publishes so the line says how long as well as why.
    const reason = readOnlyBanner(capabilities.error ?? '')

    // A record for the controls to be missing from: the smoke's own worker runs the failing
    // fixture job, and this deployment reads the same application's failed store.
    dispatch(php, 'fail')
    await page.goto(`${nocapsBase}/#/failed`)
    const record = page.getByRole('cell', { name: 'App\\Jobs\\AlwaysFails', exact: true })
    await expect(record.first()).toBeVisible({ timeout: 20_000 })
    await page
      .getByRole('row')
      .filter({ has: record })
      .first()
      .getByRole('button', { name: 'details' })
      .click()

    // The panel still describes the record; only the two actions it used to carry are gone,
    // and the line under the table says why in the service's words.
    const detail = page.locator('.jobs__detail')
    await expect(detail).toBeVisible()
    await expect(detail.getByRole('button', { name: 'Retry', exact: true })).toHaveCount(0)
    await expect(detail.getByRole('button', { name: 'Delete', exact: true })).toHaveCount(0)
    await expect(page.getByText(reason)).toBeVisible()

    // The worker rows lose the control and the column that held it, and the same reason is
    // drawn under the table rather than only in the payload.
    await page.goto(`${nocapsBase}/#/workers`)
    await expect(page.getByRole('heading', { name: 'Workers', exact: true })).toBeVisible()
    await expect(page.locator('tbody tr').first()).toBeVisible()
    await expect(page.getByRole('button', { name: 'Restart', exact: true })).toHaveCount(0)
    await expect(page.getByRole('columnheader', { name: 'Action', exact: true })).toHaveCount(0)
    await expect(page.getByText(reason)).toBeVisible()
  })

  test('an unreadable descriptor draws no card and leaves the reason in its place', async ({ page }) => {
    // The second deployment is the one whose probe refuses, so its descriptor is the unreadable
    // answer itself rather than a dressed one: what this service publishes is available false
    // with the probe's reason. The card draws only from a readable descriptor, and the line that
    // is still drawn in its place is what keeps its absence from reading as lost facts.
    await page.goto(`${nocapsBase}/#/workers`)
    await expect(page.getByRole('heading', { name: 'Workers', exact: true })).toBeVisible()

    const described = await page.request.get(`${nocapsBase}/api/v1/capabilities`)
    expect(described.status()).toBe(200)
    const { available, error } = (await described.json()) as { available: boolean; error?: string }
    expect(available).toBe(false)
    expect(error).toContain(nocapsReason)

    // No card and no terms: the branch returns null before a row is rendered, because the banner
    // is already carrying the whole story.
    await expect(page.getByRole('region', { name: 'Descriptor' })).toHaveCount(0)
    await expect(page.getByRole('term')).toHaveCount(0)
    await expect(page.getByText(readOnlyBanner(error ?? ''))).toBeVisible()
  })

  test('a repaired deployment gets its controls back without a restart', async ({ page }) => {
    // An operator repairs a deployment by installing the package. Nothing else changes: the
    // service keeps running with the configuration it started with, and the page is never
    // navigated away from. What brings the controls back is the service re-reading the
    // descriptor and the dashboard's refresh picking that answer up.
    if (php === null) {
      throw new Error('php is not on PATH')
    }
    test.setTimeout(120_000)

    await page.goto(`${nocapsBase}/#/workers`)
    await expect(page.getByRole('heading', { name: 'Workers', exact: true })).toBeVisible()
    await expect(page.getByRole('button', { name: 'Restart', exact: true })).toHaveCount(0)

    // The reason the screen gives, read from the deployment it is showing, so the assertion
    // that it leaves is about the same sentence that arrived.
    const described = await page.request.get(`${nocapsBase}/api/v1/capabilities`)
    expect(described.status()).toBe(200)
    const { available, error } = (await described.json()) as { available: boolean; error?: string }
    expect(available).toBe(false)
    const reason = readOnlyBanner(error ?? '')
    await expect(page.getByText(reason)).toBeVisible()

    // The repair, in place: the executable the running deployment already invokes starts
    // answering the probe, which is what installing the package does.
    fs.writeFileSync(nocapsWrapper, repairedWrapper(php), { mode: 0o755 })

    // Nothing is clicked and nothing is reloaded: the service's next re-read of the descriptor
    // and the dashboard's next poll are what draw the control, the column it sits in, and take
    // the read-only reason away. The wait covers one re-read interval with room for the poll
    // and the PHP run behind it.
    await expect(page.getByRole('button', { name: 'Restart', exact: true }).first()).toBeVisible({
      timeout: 60_000,
    })
    await expect(page.getByRole('columnheader', { name: 'Action', exact: true })).toBeVisible()
    await expect(page.getByText(reason)).toHaveCount(0)
  })

  test('a read-only deployment offers the re-read control to nobody but an administrator', async ({ page, context }) => {
    // The control makes the application account for itself again, so it is the administrator's,
    // which is the role the route requires; a session below it is offered nothing to press and
    // is refused by the route itself. The deployment is the one the case below repairs, while it
    // is still refusing an answer: the read-only state a refusal can be read beside is the state
    // that repair ends.
    test.setTimeout(120_000)

    await signInAs(page, context, adminBase, viewerUser)
    await page.goto(`${adminBase}/#/workers`)
    await expect(page.getByRole('heading', { name: 'Workers', exact: true })).toBeVisible()

    const described = await page.request.get(`${adminBase}/api/v1/capabilities`)
    expect(described.status()).toBe(200)
    const { available, error } = (await described.json()) as { available: boolean; error?: string }
    expect(available).toBe(false)
    const reason = readOnlyBanner(error ?? '')

    // The banner is the whole answer this session gets: the page draws no control and no
    // outcome beside it, because this session was never offered the read.
    await expect(page.getByText(reason)).toBeVisible({ timeout: 20_000 })
    await expect(page.getByRole('button', { name: 'Re-read now', exact: true })).toHaveCount(0)
    await expect(page.getByRole('status')).toHaveCount(0)

    // The same refusal at the route, carrying the token a mutation echoes: without it the
    // answer would be the CSRF check's rather than the role's, and the service names the role it
    // wants. The descriptor the deployment publishes is untouched, so the banner stays.
    const answered = await page.request.post(`${adminBase}/api/v1/capabilities/refresh`, {
      headers: { 'X-CSRF-Token': await csrfToken(page, adminBase) },
    })
    expect(answered.status()).toBe(403)
    expect((await answered.json()).error).toBe(`${administratorRole} role required`)
    await expect(page.getByText(reason)).toBeVisible()
    const after = (await (await page.request.get(`${adminBase}/api/v1/capabilities`)).json()) as {
      available: boolean
    }
    expect(after.available).toBe(false)
  })

  test('an administrator re-reads a deployment that is still read-only and keeps that answer', async ({ page, context }) => {
    // Asking for the read is how an administrator finds out whether a repair worked, and "it did
    // not" is an answer: the control repeats the deployment's own sentence, the banner that
    // explains the withheld controls stays, and the controls stay withheld. The deployment is the
    // one nothing repairs, so this answer cannot be the repair the case below makes.
    test.setTimeout(120_000)

    await signInAs(page, context, stuckBase, smokeUser)
    await page.goto(`${stuckBase}/#/workers`)
    await expect(page.getByRole('heading', { name: 'Workers', exact: true })).toBeVisible()

    // The sentence this deployment gives, read from the deployment the screen is showing, so the
    // answer the read produces can be compared with the banner it is drawn beside.
    const described = await page.request.get(`${stuckBase}/api/v1/capabilities`)
    expect(described.status()).toBe(200)
    const { available, error } = (await described.json()) as { available: boolean; error?: string }
    expect(available).toBe(false)
    const reason = readOnlyBanner(error ?? '')
    await expect(page.getByText(reason)).toBeVisible({ timeout: 20_000 })

    // The control is offered because this session holds the role that may press it, and the
    // controls it exists to bring back are still withheld: nothing has been repaired here.
    const reread = page.getByRole('button', { name: 'Re-read now', exact: true })
    await expect(reread).toBeEnabled()
    await expect(page.getByRole('button', { name: 'Restart', exact: true })).toHaveCount(0)

    await reread.click()

    // The read answered, and the answer is the deployment: the service's own still-read-only
    // sentence, ending in the reason the banner already carries. It is the answer to the call and
    // not a failure of it, so the page reports it as a result rather than an error.
    const escaped = nocapsReason.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
    await expect(page.getByRole('status')).toHaveText(
      new RegExp(`^Still read-only: .*${escaped}$`),
    )

    // Nothing was repaired, so nothing beside it changed: the banner is still the one the page
    // read, the worker rows still carry no control and no column for one, and the button is
    // offered again because the read it started is over — a control left disabled would make the
    // second attempt impossible.
    await expect(page.getByText(reason)).toBeVisible()
    await expect(page.getByRole('button', { name: 'Restart', exact: true })).toHaveCount(0)
    await expect(page.getByRole('columnheader', { name: 'Action', exact: true })).toHaveCount(0)
    await expect(reread).toBeEnabled()

    // And the published descriptor is the one the page arrived with: the read ran against this
    // deployment and found it unchanged, rather than the page keeping an older answer.
    const answered = await page.request.get(`${stuckBase}/api/v1/capabilities`)
    expect(answered.status()).toBe(200)
    const published = (await answered.json()) as { available: boolean; error?: string }
    expect(published.available).toBe(false)
    expect(published.error).toBe(error)
  })

  test('an administrator re-reads a repaired deployment and keeps what the read found', async ({ page, context }) => {
    // The control is the administrator's, because it makes the application account for itself
    // again, and what it is for is answering whether a repair worked. That answer is drawn
    // beside the banner — and it outlives the banner, because a successful read is exactly what
    // removes it: what the read found is still on screen once the controls are back.
    if (php === null) {
      throw new Error('php is not on PATH')
    }
    test.setTimeout(120_000)

    // The third deployment's user holds the administrator role, and the form on that origin is
    // where the role is signed in: the session the hook left belongs to the other deployment.
    await signInAs(page, context, adminBase, smokeUser)
    await page.goto(`${adminBase}/#/workers`)
    await expect(page.getByRole('heading', { name: 'Workers', exact: true })).toBeVisible()

    // The reason is the deployment's own, read from the deployment this screen is showing, so
    // the assertion that it leaves is about the sentence that arrived.
    const described = await page.request.get(`${adminBase}/api/v1/capabilities`)
    expect(described.status()).toBe(200)
    const { available, error } = (await described.json()) as { available: boolean; error?: string }
    expect(available).toBe(false)
    const reason = readOnlyBanner(error ?? '')
    await expect(page.getByText(reason)).toBeVisible({ timeout: 20_000 })

    // The control is offered beside the banner because this session holds the role that may
    // press it, and the controls themselves are withheld as they were before it existed.
    const reread = page.getByRole('button', { name: 'Re-read now', exact: true })
    await expect(reread).toBeEnabled()
    await expect(page.getByRole('button', { name: 'Restart', exact: true })).toHaveCount(0)

    // The repair, in place: the executable the running deployment already invokes starts
    // answering the probe, which is what installing the package does. Nothing is restarted and
    // the page is never navigated away from.
    fs.writeFileSync(adminWrapper, repairedWrapper(php), { mode: 0o755 })

    // A read of a local deployment lasts milliseconds, so the state the control is in while one
    // is in flight would be gone before a reader saw it. The request the click makes is parked
    // at the socket instead: it has provably not reached the service, so the control is read
    // against an outstanding read rather than a fast one, and the case releases it after.
    let release!: () => void
    const held = new Promise<void>((resolve) => {
      release = resolve
    })
    const refresh = await dress(page, '**/api/v1/capabilities/refresh')
    refresh.answer({ kind: 'through', until: held })

    await reread.click()

    // In flight, the control says so and carries no way to press it again: a second read while
    // the first is outstanding would start a second command on the application's host.
    await expect.poll(() => refresh.parked()).toBe(1)
    const busy = page.getByRole('button', { name: 'Re-reading…', exact: true })
    await expect(busy).toBeDisabled()

    // Released, the request reaches the service, which reads the repaired deployment.
    release()

    // The controls return from the descriptor this read published, not from the next poll and
    // not from a reload: the request the button made is what the page now draws. The control
    // that was disabled is gone with the banner, and what the read found is in its place.
    await expect(page.getByRole('button', { name: 'Restart', exact: true }).first()).toBeVisible({
      timeout: 30_000,
    })
    await expect(page.getByText(reason)).toHaveCount(0)
    await expect(busy).toHaveCount(0)
    await expect(reread).toHaveCount(0)

    // What the read found stays on screen after the banner and the button it was drawn beside
    // are gone: it is the confirmation the administrator clicked for, and a notice unmounted
    // with the banner would blank it at the moment it became the answer (docs/adr/0014).
    await expect(page.getByRole('status')).toHaveText(/^Readable: schema \d+/)
  })

  test('a failed screen re-reads a repaired deployment and keeps its two controls', async ({
    page,
    context,
  }) => {
    // The failed screen carries the same control the workers screen does, and the same promise:
    // the repair is confirmed by the request the administrator makes, not by the next poll, and
    // what the read found stays on screen once the banner it was drawn beside is gone.
    if (php === null) {
      throw new Error('php is not on PATH')
    }
    test.setTimeout(120_000)

    await signInAs(page, context, failedBase, smokeUser)
    await page.goto(`${failedBase}/#/failed`)
    await expect(page.getByRole('heading', { name: 'Failed jobs', exact: true })).toBeVisible()

    // The reason is the deployment's own, read from the deployment this screen is showing, so
    // the assertion that it leaves is about the sentence that arrived.
    const described = await page.request.get(`${failedBase}/api/v1/capabilities`)
    expect(described.status()).toBe(200)
    const { available, error } = (await described.json()) as { available: boolean; error?: string }
    expect(available).toBe(false)
    const reason = readOnlyBanner(error ?? '')

    // A record for the two controls to be missing from. The failed store belongs to the fixture,
    // not to this deployment, so a fresh attempt is dispatched where every other case dispatches
    // it rather than depending on what an earlier case left behind.
    dispatch(php, 'fail')
    const record = page.getByRole('cell', { name: 'App\\Jobs\\AlwaysFails', exact: true })
    await expect(record.first()).toBeVisible({ timeout: 20_000 })
    await page
      .getByRole('row')
      .filter({ has: record })
      .first()
      .getByRole('button', { name: 'details' })
      .click()

    // The panel still describes the record; the two actions it would carry are gone, and the
    // reason the screen gives is the deployment's own sentence.
    const detail = page.getByRole('region', { name: 'Failed job detail', exact: true })
    await expect(detail).toBeVisible()
    await expect(detail.getByRole('button', { name: 'Retry', exact: true })).toHaveCount(0)
    await expect(detail.getByRole('button', { name: 'Delete', exact: true })).toHaveCount(0)
    await expect(page.getByText(reason)).toBeVisible({ timeout: 20_000 })

    const reread = page.getByRole('button', { name: 'Re-read now', exact: true })
    await expect(reread).toBeEnabled()

    // The repair, in place: the executable the running deployment already invokes starts
    // answering the probe, which is what installing the package does.
    fs.writeFileSync(failedWrapper, repairedWrapper(php), { mode: 0o755 })

    await reread.click()

    // The two controls return from the descriptor this read published, in the panel that was
    // open when it was pressed, and the banner they were missing from is gone. Enabled rather
    // than merely drawn, because a disabled and an offered control look alike in a visible
    // check, and it is the press that the repair is supposed to make possible.
    await expect(detail.getByRole('button', { name: 'Retry', exact: true })).toBeEnabled({
      timeout: 30_000,
    })
    await expect(detail.getByRole('button', { name: 'Delete', exact: true })).toBeEnabled()
    await expect(page.getByText(reason)).toHaveCount(0)
    await expect(reread).toHaveCount(0)

    // What the read found outlives the banner it was drawn beside: it is the confirmation the
    // administrator clicked for (docs/adr/0014).
    await expect(page.getByRole('status')).toHaveText(/^Readable: schema \d+/)
  })

  test('a deep link outside the navigation loads the shell instead of a 404', async ({ page }) => {
    const response = await page.goto(`${base}/queues/anything`)

    // The server answers the bundle's shell for a client route; it is the hash router, not
    // the server, that decides which screen that is.
    expect(response?.status()).toBe(200)
    await expect(page.getByRole('navigation')).toBeVisible()
    await expect(page.getByRole('link', { name: 'Jobs' })).toBeVisible()
  })
})

// dispatch queues one fixture job on the smoke's own queue, in the environment the service
// and its worker read.
function dispatch(phpPath: string, ...args: string[]): void {
  execFileSync(phpPath, ['dispatch.php', ...args], {
    cwd: fixture,
    env: { ...process.env, ...fixtureEnv, GOHORIZON_E2E_QUEUE: queue },
    stdio: 'inherit',
  })
}

function commandOnPath(name: string): string | null {
  try {
    return execFileSync('sh', ['-c', `command -v ${name}`], { encoding: 'utf8' }).trim() || null
  } catch {
    return null
  }
}

function configYAML(port: number, dir: string, php: string, passwordHash: string): string {
  return `version: 1

server:
  listen: "127.0.0.1:${port}"
  auth:
    session_key_env: GOHORIZON_SMOKE_SESSION_KEY
    session_hours: 1
    users:
      - name: ${smokeUser}
        password_hash: ${JSON.stringify(passwordHash)}
        role: operator
      - name: ${viewerUser}
        password_hash: ${JSON.stringify(passwordHash)}
        role: viewer

storage:
  driver: sqlite
  path: ${JSON.stringify(path.join(dir, 'metrics.db'))}

redis:
  address: "${redis.host}:${redis.port}"
  password_env: GOHORIZON_REDIS_PASSWORD
  db: ${redis.db}

applications:
  - id: ${application}
    name: GoHorizon browser smoke fixture
    path: ${JSON.stringify(fixture)}
    php: ${JSON.stringify(php)}
    artisan: artisan
    environment: e2e
    redis_connection: redis
    supervisors:
      - id: smoke
        queues:
          - ${queue}
        balance:
          strategy: fixed
        workers:
          min: 1
          max: 1
        worker:
          sleep: 1
          tries: 1
          timeout: 6
          memory: 128
        shutdown_grace: 30
        restart_backoff: 1
      - id: extra
        queues:
          - ${extraQueue}
        balance:
          strategy: fixed
        workers:
          min: 2
          max: 2
        worker:
          sleep: 1
          tries: 1
          timeout: 6
          memory: 128
        shutdown_grace: 30
        restart_backoff: 1
      - id: ${crashy}
        queues:
          - ${crashyQueue}
        balance:
          strategy: fixed
        workers:
          min: 1
          max: 1
        worker:
          sleep: 1
          tries: 1
          timeout: 6
          memory: 128
        shutdown_grace: 30
        # The backoff is both the window a crash leaves the page to fetch in and, doubled plus
        # thirty seconds, the stable run that clears the loop: the lowest keeps both shortest.
        restart_backoff: 1
`
}

// refusingConfigYAML is a deployment whose PHP refuses the capabilities command: the fixture and
// Redis database of this smoke, under application and queue names of its own, one idle worker on
// a queue nothing is dispatched to so it cannot take the work the cases above dispatch, and a
// store file of its own. Four of them are configured, because a repair is one-way: `nocaps` is
// repaired on disk and read back by the service's own re-read, `admin` is repaired by the
// administrator who presses the control on the workers screen, `failed` is repaired the same way
// on the failed screen, and `stuck` is repaired by nobody — it is where the administrator's read
// finds a deployment that is still read-only.
// refusingWrapper is a PHP executable that refuses only `gohorizon:capabilities`, with the
// reason the service is expected to publish; every other command reaches the fixture's own
// interpreter.
function refusingWrapper(php: string): string {
  return `#!/bin/sh\nfor arg in "$@"; do\n  if [ "$arg" = "gohorizon:capabilities" ]; then\n    echo '${nocapsReason}' >&2\n    exit 1\n  fi\ndone\nexec ${JSON.stringify(php)} "$@"\n`
}

// repairedWrapper is the same executable once the package is installed: it answers every
// command, the capabilities probe included.
function repairedWrapper(php: string): string {
  return `#!/bin/sh\nexec ${JSON.stringify(php)} "$@"\n`
}

function refusingConfigYAML(
  port: number,
  dir: string,
  php: string,
  passwordHash: string,
  deployment: {
    application: string
    queue: string
    name: string
    store: string
    users: { name: string; role: string }[]
  },
): string {
  // A deployment with no users has no auth block at all, which is how the service starts open.
  const authBlock =
    deployment.users.length === 0
      ? ''
      : `  auth:
    session_key_env: GOHORIZON_SMOKE_SESSION_KEY
    session_hours: 1
    users:
${deployment.users
          .map(
            (user) => `      - name: ${user.name}
        password_hash: ${JSON.stringify(passwordHash)}
        role: ${user.role}`,
          )
          .join('\n')}
`
  return `version: 1

server:
  listen: "127.0.0.1:${port}"
${authBlock}
storage:
  driver: sqlite
  path: ${JSON.stringify(path.join(dir, deployment.store))}

redis:
  address: "${redis.host}:${redis.port}"
  password_env: GOHORIZON_REDIS_PASSWORD
  db: ${redis.db}

applications:
  - id: ${deployment.application}
    name: ${deployment.name}
    path: ${JSON.stringify(fixture)}
    php: ${JSON.stringify(php)}
    artisan: artisan
    environment: e2e
    redis_connection: redis
    supervisors:
      - id: idle
        queues:
          - ${deployment.queue}
        balance:
          strategy: fixed
        workers:
          min: 1
          max: 1
        worker:
          sleep: 1
          tries: 1
          timeout: 6
          memory: 128
        shutdown_grace: 30
        restart_backoff: 1
`
}

function freePort(): Promise<number> {
  return new Promise((resolve, reject) => {
    const server = net.createServer()
    server.on('error', reject)
    server.listen(0, '127.0.0.1', () => {
      const address = server.address()
      const port = typeof address === 'object' && address !== null ? address.port : 0
      server.close(() => (port === 0 ? reject(new Error('no free port')) : resolve(port)))
    })
  })
}

// signIn asks the service for a session and returns the token its cookie carries, which is
// what both the browser and the direct calls below present.
async function signIn(): Promise<string> {
  const response = await fetch(`${base}/api/v1/session`, {
    method: 'POST',
    headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
    body: JSON.stringify({ name: smokeUser, password: smokePassword }),
    signal: AbortSignal.timeout(3_000),
  })
  if (!response.ok) {
    throw new Error(`sign-in returned ${response.status}`)
  }
  const cookie = response.headers
    .getSetCookie()
    .find((header) => header.startsWith(`${sessionCookie}=`))
  if (cookie === undefined) {
    throw new Error('sign-in answered without the session cookie')
  }
  return cookie.slice(sessionCookie.length + 1).split(';')[0]
}

// signInAs starts a case as one of a deployment's users, on the origin it is given. The form is
// where a person would start, so the case signs in there rather than borrowing the session the
// hook left on the context: the viewer's refusal and the administrator's control are both
// answers to the role the form issued, and the third deployment holds that role under the name
// the first one carries as operator.
async function signInAs(
  page: Page,
  context: BrowserContext,
  origin: string,
  name: string,
): Promise<void> {
  await context.clearCookies()
  await page.goto(`${origin}/`)
  await page.getByLabel('Name').fill(name)
  await page.getByLabel('Password').fill(smokePassword)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'Overview', exact: true })).toBeVisible()
}

// csrfToken reads the double-submit token the dashboard echoes on a mutation. The session route
// issues one when the jar has none, and the browser's jar is where the page reads it, so this
// asks through the browser rather than minting a token of its own.
async function csrfToken(page: Page, origin = base): Promise<string> {
  const response = await page.request.get(`${origin}/api/v1/session`)
  if (!response.ok()) {
    throw new Error(`session read returned ${response.status()}`)
  }
  const cookie = (await page.context().cookies(origin)).find(
    (candidate) => candidate.name === csrfCookie,
  )
  if (cookie === undefined) {
    throw new Error('the session route answered without a CSRF cookie')
  }
  return cookie.value
}

// getJSON reads the API the way the pages do, cookie and all: every endpoint below the session
// routes answers 401 without one.
async function getJSON(url: string): Promise<unknown> {
  const response = await fetch(url, {
    signal: AbortSignal.timeout(3_000),
    headers: { Cookie: `${sessionCookie}=${session}` },
  })
  if (!response.ok) {
    throw new Error(`${url} returned ${response.status}`)
  }
  return response.json()
}

// waitFor polls until the condition holds, so a slow worker or a slow first inspect is a
// longer wait rather than a flaky test. Its failure carries the service log, which is where
// a store it cannot read or a worker that never started says so.
async function waitFor(
  what: string,
  condition: () => Promise<boolean>,
  timeoutMs = pollMs,
): Promise<void> {
  const deadline = Date.now() + timeoutMs
  let last = ''
  while (Date.now() < deadline) {
    try {
      if (await condition()) {
        return
      }
    } catch (failure) {
      last = String(failure)
    }
    await new Promise((resolve) => setTimeout(resolve, 250))
  }
  throw new Error(`the service did not ${what} within ${timeoutMs} ms (${last})\n${readLog()}`)
}

// HistoryBucket is the part of the metrics payload the charts are drawn from, in the shape the
// API sends it; the page converts it, and so does this file.
interface HistoryBucket {
  start: string
  processed: number
  released: number
  failed: number
  timed_out: number
  duration_ms: number
}

// History is the window a chart covers: the resolution the store answered at, and its buckets.
interface History {
  queue: string
  resolution: 'minute' | 'hourly' | 'daily'
  buckets: HistoryBucket[]
}

// HealthReport is the part of the report the supervisor and queue screens are read against,
// in the shape the API sends it; the pages convert it, and so does this file.
interface HealthReport {
  status: string
  telemetry: {
    events: number
    duplicates: number
    invalid: number
    errors: number
    failing: boolean
    last_error?: string
  }
  queues: { connection?: string; error?: string; depths: QueueDepth[] | null }
  supervisors?: SupervisorReport[] | null
}

interface QueueDepth {
  queue: string
  pending: number | null
  reserved: number | null
  delayed: number | null
  oldest_pending_at: number | null
  oldest_pending_error?: string
}

interface SupervisorReport {
  id: string
  running: number
  desired: number
  crashed: number
  escalations: number
  workers: WorkerReport[] | null
}

interface WorkerReport {
  uuid: string
  queue: string
  pid: number
  state: string
  restarts: number
  last_exit_code: number
  last_exit_reason?: string
  adopted: boolean
  crash_looping: boolean
}

// Descriptor is the part of the capabilities document the card is read against, in the shape the
// API sends it; every other field travels through an edited answer untouched.
interface Descriptor {
  payload_schemas?: PayloadSchemas
  application_payload_schemas?: PayloadSchemas
}

interface PayloadSchemas {
  inspect: number
  failed_jobs: number
}

// JobsPayload is a page of job history as the API sends it: the page turns it into rows and
// a detail pane, and so does this file.
interface JobsPayload {
  jobs: JobAttempt[]
  next_before: string
}

interface JobAttempt {
  id: string
  job_id: string
  uuid: string
  class: string
  queue: string
  outcome: string
  attempts: number
  duration_ms: number
  finished_at: string
  exception: { class: string; message: string } | null
}

// FailedJobsPayload is a page of the application's own failed store, which the direct waits
// above read to know a record exists before a screen is opened.
interface FailedJobsPayload {
  failed_jobs: { id: string; uuid: string; queue: string; job: string; failed_at: string; exception: string }[]
  next_before: string
}

// answered runs action and returns the body of the first response the page itself receives that
// matches. The body is read as the response arrives: a body read after the page has moved on
// (a navigation, or a poll that landed meanwhile) is gone, and that is what used to fail here.
// A response whose body is already gone is skipped, and the wait goes on for the next one.
async function answered<T>(
  page: Page,
  matches: (candidate: Response) => boolean,
  action: () => Promise<unknown>,
): Promise<T> {
  let listener: ((candidate: Response) => void) | undefined
  const body = new Promise<T>((resolve) => {
    listener = (candidate) => {
      if (!matches(candidate)) return
      candidate.json().then(
        (value) => resolve(value as T),
        () => {},
      )
    }
    page.on('response', listener)
  })
  try {
    await action()
    return await withDeadline(body, 30_000, 'the page to receive a matching response')
  } finally {
    page.off('response', listener!)
  }
}

// withDeadline is the wait waitForResponse used to have: it fails with what it was waiting for.
function withDeadline<T>(pending: Promise<T>, ms: number, what: string): Promise<T> {
  let timer: NodeJS.Timeout | undefined
  const deadline = new Promise<never>((_, reject) => {
    timer = setTimeout(() => reject(new Error(`timed out after ${ms}ms waiting for ${what}`)), ms)
  })
  return Promise.race([pending, deadline]).finally(() => clearTimeout(timer))
}

// readHealth opens a screen and returns the report it rendered, because the response the page
// itself made is the only honest source for the numbers it should show.
async function readHealth(page: Page, url: string): Promise<HealthReport> {
  return answered<HealthReport>(
    page,
    (candidate) => candidate.url().includes('/api/v1/health') && candidate.ok(),
    () => page.goto(url),
  )
}

// idlePoolWorker picks the pool the smoke's jobs do not run through, and one of its workers: a
// restart there interrupts nothing, because the pool keeps its other worker while this one is
// stopped and replaced.
function idlePoolWorker(report: HealthReport): { pool: SupervisorReport; target: WorkerReport } {
  const pool = (report.supervisors ?? []).find((supervisor) =>
    (supervisor.workers ?? []).some((worker) => worker.queue === extraQueue),
  )
  const target = (pool?.workers ?? []).find((worker) => worker.queue === extraQueue)
  if (pool === undefined || target === undefined) {
    throw new Error(`the report lists no worker on the ${extraQueue} queue`)
  }
  return { pool, target }
}

// recycled reports whether the pool is whole again with the restarted slot running on a new
// pid. A restart is a recycle: the worker keeps its uuid, which names the slot, and the pid is
// what changes.
async function recycled(pool: SupervisorReport, target: WorkerReport): Promise<boolean> {
  const next = (await getJSON(`${base}/api/v1/health`)) as HealthReport
  const supervisor = (next.supervisors ?? []).find((candidate) => candidate.id === pool.id)
  const workers = (supervisor?.workers ?? []).filter((worker) => worker.queue === target.queue)
  const slot = workers.find((worker) => worker.uuid === target.uuid)
  return (
    workers.length === pool.desired &&
    slot !== undefined &&
    slot.pid !== target.pid &&
    workers.every((worker) => worker.state === 'running')
  )
}

// restartRecord is the restart audit record written since `since`, which is the one durable
// trace the action leaves.
function restartRecord(since: number): AuditRecord | undefined {
  return auditLines()
    .slice(since)
    .find((line) => line.action === 'worker-restart')
}

// readJobs opens the jobs screen and returns the page it was given, because the response the
// page itself made is the only honest source for the attempt its detail should describe.
async function readJobs(page: Page, url: string): Promise<JobsPayload> {
  return answered<JobsPayload>(
    page,
    (candidate) => candidate.url().includes('/api/v1/jobs') && candidate.ok(),
    () => page.goto(url),
  )
}

// readHistory opens the metrics screen, selects the queue the smoke ran on, and returns the
// payload the page charted, because the response the page itself made is the only honest
// source for the numbers it should draw. With two queues configured the page's default is not
// the smoke's queue by definition, so the selection is made here rather than assumed.
async function readHistory(page: Page, url: string, queueName: string): Promise<History> {
  const metricsResponse = (candidate: Response) =>
    candidate.url().includes('/api/v1/metrics') && candidate.ok()

  let history = await answered<History>(page, metricsResponse, () => page.goto(url))
  if (history.queue !== queueName) {
    history = await answered<History>(page, metricsResponse, () =>
      page.getByLabel('Queue').selectOption(queueName),
    )
  }
  return history
}

// An answer the page can be given in place of the service's own. Every failure below is
// produced this way, because the service the suite starts is healthy for all of them: the
// request the page itself makes is intercepted and answered from a knob the case turns.
//   through — the service's own answer, untouched: the state a case was dressing is over.
//   status  — a status with no report in it, worded by whatever the page says for that status.
//   report  — the service's own report with these edits, so only what the case names differs on
//             screen. A degraded lock answers 503 with its report still in the body, so that
//             status is the answer's, not the body's.
//   descriptor — the service's own capabilities document with these edits, for a disagreement
//             the healthy fixture never produces because it emits what it reads.
//   descriptor — the service's own capabilities document with these edits, for a disagreement
//             the healthy fixture never produces because it emits what it reads.
// until holds any of them at the socket, because some states only last while a read is in
// flight. A held request must be released while the page that asked for it is still mounted:
// leaving a screen aborts its read. While a request is parked the helper says so, which is how
// a case knows its waiting line is drawn against an outstanding read rather than a slow one.
type Gate = { until?: Promise<void> }
type Answer =
  | (Gate & { kind: 'through' })
  // reason is the service's own sentence, which a screen that reports a refusal has to repeat.
  | (Gate & { kind: 'status'; status: number; reason?: string })
  | (Gate & { kind: 'report'; edit: (report: HealthReport) => HealthReport; status?: number })
  | (Gate & { kind: 'descriptor'; edit: (descriptor: Descriptor) => Descriptor })
  | (Gate & { kind: 'descriptor'; edit: (descriptor: Descriptor) => Descriptor })

// dress answers every endpoint it is given from one knob, so a case reads as the answers it
// turns through rather than as route plumbing, and a state that lasts until the case says it
// is over does not depend on a poll landing while an assertion is reading.
async function dress(page: Page, ...endpoints: string[]) {
  let answer: Answer = { kind: 'through' }
  // How many requests are waiting at the gate right now. A waiting line is only evidence of an
  // outstanding read while something is actually parked, so cases read this rather than assume
  // the answer has not come back yet; a screen that replaces its read parks two at once.
  let waiting = 0
  for (const endpoint of endpoints) {
    await page.route(endpoint, async (route: Route) => {
      // The gate is read first and the answer after it: a case that holds a request switches
      // the knob and then releases, so the released request gets the answer it turned to.
      const gate = answer.until
      if (gate !== undefined) {
        waiting++
        try {
          await gate
        } finally {
          waiting--
        }
      }
      const answering = answer
      if (answering.kind === 'through') {
        await route.continue()
        return
      }
      if (answering.kind === 'status') {
        await route.fulfill({
          status: answering.status,
          contentType: 'application/json',
          body: answering.reason === undefined ? '{}' : JSON.stringify({ error: answering.reason }),
        })
        return
      }
      // The service's own answer, edited as the case asked, so nothing but what it edits changes
      // on screen.
      const edited = async <T>(edit: (body: T) => T, status = 200) => {
        const response = await route.fetch()
        await route.fulfill({
          status,
          contentType: 'application/json',
          body: JSON.stringify(edit((await response.json()) as T)),
        })
      }
      if (answering.kind === 'report') {
        await edited(answering.edit, answering.status)
        return
      }
      await edited(answering.edit)
    })
  }
  return {
    answer(next: Answer) {
      answer = next
    },
    // A parked request has not been answered, so anything the page draws while this is above
    // zero was drawn against a read that is genuinely outstanding, and the number says how many.
    parked() {
      return waiting
    },
  }
}

// attemptCount is every outcome a bucket holds, which is what the page stacks a column from.
function attemptCount(bucket: HistoryBucket): number {
  return bucket.processed + bucket.released + bucket.failed + bucket.timed_out
}

// countNoun is the page's rule for a tally — one is singular, everything else including zero
// takes the plural — and the one place a noun's wording lives on this side. It is mirrored
// here rather than imported so the smoke can disagree with the page instead of sharing its
// answer; the page's own countNoun words the same three nouns.
// readOnlyBanner is the line a withheld control leaves under a screen: "Read-only for 12 minutes:
// <the service's reason>". The age counts from the instant the descriptor publishes, and its own
// wording is pinned by the dashboard's unit tests (web/src/capabilities.test.ts), so any of those
// reads are accepted here while the sentence after the colon is matched exactly.
function readOnlyBanner(reason: string): RegExp {
  const escaped = reason.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  return new RegExp(
    `^Read-only for (?:less than a minute|\\d+ (?:minute|minutes|hour|hours|day|days)): ${escaped}$`,
  )
}

function countNoun(count: number, noun: string): string {
  return `${count} ${noun}${count === 1 ? '' : 's'}`
}

// killWorker sends the crash and reports whether the process was still there. A worker that
// exited between the report and the signal is the supervisor's to replace, so that race is a
// retry rather than a test failure.
function killWorker(pid: number): boolean {
  try {
    process.kill(pid, 'SIGKILL')
    return true
  } catch (failure) {
    if ((failure as NodeJS.ErrnoException).code === 'ESRCH') {
      return false
    }
    throw failure
  }
}

// crashyWorker reads the third supervisor's worker, which is the one this smoke kills.
async function crashyWorker(): Promise<WorkerReport | undefined> {
  const report = (await getJSON(`${base}/api/v1/health`)) as HealthReport
  return (report.supervisors ?? []).find((supervisor) => supervisor.id === crashy)?.workers?.[0]
}

// waitForCrashyWorker polls that worker until it matches, so a crash, a restart and a state
// the manager has not written yet are all a longer wait rather than a flake.
async function waitForCrashyWorker(
  what: string,
  matches: (worker: WorkerReport) => boolean,
): Promise<WorkerReport> {
  await waitFor(what, async () => {
    const worker = await crashyWorker()
    return worker !== undefined && matches(worker)
  })

  const worker = await crashyWorker()
  if (worker === undefined) {
    throw new Error(`the ${crashy} supervisor did not ${what}`)
  }
  return worker
}

// stateCell is the workers table's state column: the state, then the badges the report asked
// for, which the page renders against it with no separator between them.
function stateCell(worker: WorkerReport): string {
  return worker.state + (worker.crash_looping ? 'crash looping' : '') + (worker.adopted ? 'adopted' : '')
}

// numberCell is the page's wording for a sampled depth: a count the driver could not report
// is "unknown", never a zero it did not sample.
function numberCell(value: number | null): string {
  return value === null ? 'unknown' : String(value)
}

// durationText is the jobs table's and the detail pane's wording for an attempt: milliseconds
// when it was quick, tenths of a second when it was not.
function durationText(milliseconds: number): string {
  return milliseconds < 1000 ? `${milliseconds} ms` : `${(milliseconds / 1000).toFixed(1)} s`
}

// averageMs is what the page divides a bucket's duration by, and what it writes in a column's
// title: nothing at all for a bucket that ran nothing, rather than an instant job.
function averageMs(bucket: HistoryBucket): number {
  const attempts = attemptCount(bucket)
  return attempts === 0 ? 0 : Math.round(bucket.duration_ms / attempts)
}

// RecordedJob is the part of a stored attempt these waits read: that the worker ran this
// class at all, what it threw when it failed, and when it finished.
interface RecordedJob {
  class?: string
  uuid?: string
  finished_at?: string
  exception?: { message?: string } | null
}

// waitForJob polls the job endpoint until one recorded attempt matches and returns it,
// because a browser cannot be asked to show a row the recorder has not written yet.
async function waitForJob(
  what: string,
  query: string,
  matches: (job: RecordedJob) => boolean,
): Promise<RecordedJob> {
  await waitFor(what, async () => (await recordedJobs(query)).some(matches))

  const match = (await recordedJobs(query)).find(matches)
  if (match === undefined) {
    throw new Error(`the service did ${what}, but its page no longer lists it`)
  }
  return match
}

async function recordedJobs(query: string): Promise<RecordedJob[]> {
  const page = (await getJSON(`${base}/api/v1/jobs?${query}&limit=10`)) as { jobs?: RecordedJob[] }
  return page.jobs ?? []
}

// AuditRecord is the part of an audit line this file reads, in the shape the service writes
// it: one JSON object per line under msg=audit (docs/adr/0010).
interface AuditRecord {
  msg?: string
  action?: string
  outcome?: string
  user?: string
  role?: string
  address?: string
  detail?: string
}

// auditLines reads the audit records the service has written so far. The file is the one the
// service's own stderr was redirected to, so it also holds ordinary log lines and a line that
// is still being written: neither parses as a record, and both are skipped.
function auditLines(): AuditRecord[] {
  let text = ''
  try {
    text = fs.readFileSync(path.join(dir, 'gohorizon.log'), 'utf8')
  } catch {
    return []
  }
  const records: AuditRecord[] = []
  for (const line of text.split('\n')) {
    if (line.trim() === '') {
      continue
    }
    try {
      const record = JSON.parse(line) as AuditRecord
      if (record.msg === 'audit') {
        records.push(record)
      }
    } catch {
      // Not a line this file wrote.
    }
  }
  return records
}

function readLog(): string {
  try {
    return fs.readFileSync(path.join(dir, 'gohorizon.log'), 'utf8').split('\n').slice(-40).join('\n')
  } catch {
    return ''
  }
}

// stopService ends the service's process group: the supervisor handles SIGTERM by stopping
// its worker, and the group kill is what guarantees no worker of the smoke survives.
function stopService(child: ChildProcess | undefined): void {
  const pid = child?.pid
  if (pid === undefined) {
    return
  }
  try {
    process.kill(-pid, 'SIGTERM')
  } catch {
    return
  }
  const deadline = Date.now() + 20_000
  while (Date.now() < deadline) {
    try {
      process.kill(-pid, 0)
    } catch {
      return
    }
    Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 200)
  }
  try {
    process.kill(-pid, 'SIGKILL')
  } catch {
    // already gone
  }
}
