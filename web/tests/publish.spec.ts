import { expect, test, type Page } from '@playwright/test'
import { spawn } from 'node:child_process'
import { createHash } from 'node:crypto'
import { copyFile, mkdir, mkdtemp, readFile, rmdir, unlink, writeFile } from 'node:fs/promises'
import { dirname, join, resolve } from 'node:path'
import { createInterface } from 'node:readline'
import { fileURLToPath } from 'node:url'

const fixtureDir = process.env.SHAREPORT_FIXTURE_DIR || ''
const fixtureExe = process.env.SHAREPORT_FIXTURE_EXE || ''
const appRoot = fileURLToPath(new URL('../../', import.meta.url))
const prototype = process.env.SHAREPORT_PROTOTYPE_URL

async function compareLayout(actual: Page, reference: Page, selectors: string[]) {
  await Promise.all([actual, reference].map(page => page.evaluate(async () => {
    await document.fonts.ready
    window.scrollTo(0, 0)
  })))
  for (const selector of selectors) {
    const [current, original] = await Promise.all([actual, reference].map(page => page.locator(selector).boundingBox()))
    expect(current, selector).not.toBeNull()
    expect(original, selector).not.toBeNull()
    for (const key of ['x', 'y', 'width'] as const) expect(Math.abs(current![key] - original![key]), selector + ' ' + key).toBeLessThanOrEqual(1)
  }
}

async function launch(data: string, port = '') {
  const child = spawn(fixtureExe, ['-test.run=^TestBrowserFixture$', '-test.v'], {
    env: { ...process.env, SHAREPORT_BROWSER_FIXTURE: data, SHAREPORT_BROWSER_LAN_PORT: port }, windowsHide: true,
  })
  let output = ''
  child.stderr.on('data', value => { output += String(value) })
  const lines = createInterface({ input: child.stdout })
  const end = new Promise<number | null>(done => child.once('close', done))
  const address = await new Promise<string>((done, fail) => {
    const timer = setTimeout(() => { child.kill(); fail(new Error('fixture timed out')); }, 20_000)
    lines.on('line', line => {
      if (line.startsWith('BROWSER_FIXTURE ')) {
        clearTimeout(timer)
        done(line.slice('BROWSER_FIXTURE '.length))
      } else output += line + '\n'
    })
    child.once('error', error => { clearTimeout(timer); fail(error) })
    child.once('close', code => { clearTimeout(timer); fail(new Error('fixture exited ' + code + '\n' + output)) })
  })
  let closing = false
  return {
    address,
    async crash() {
      if (closing) return
      closing = true
      child.kill('SIGKILL')
      await end
    },
    async close() {
      if (closing) return
      closing = true
      child.stdin.end()
      const timer = setTimeout(() => child.kill(), 5000)
      const status = await end
      clearTimeout(timer)
      expect(status, output).toBe(0)
    },
  }
}

async function chooseVisitorIP(page: Page, previous: URL): Promise<URL> {
  await page.getByRole('button', { name: '本机设置' }).click()
  const settings = page.getByRole('dialog', { name: '本机设置' })
  const select = settings.getByRole('combobox', { name: '访客地址' })
  await expect(select).toBeEnabled()
  const addresses = await select.evaluate(element => Array.from((element as HTMLSelectElement).options, option => option.disabled ? '' : option.value).filter(Boolean))
  const ip = addresses.find(address => address !== previous.hostname) ?? addresses[0]
  expect(ip).toBeTruthy()
  const saving = page.waitForResponse(response => response.url().endsWith('/api/local/settings/visitor-address') && response.request().method() === 'PUT')
  await select.selectOption(ip)
  expect((await saving).status()).toBe(200)
  await expect(select).toHaveValue(ip)
  await settings.getByRole('button', { name: '关闭' }).click()
  const next = new URL(previous)
  next.hostname = ip
  return next
}

async function expectCopiedLink(page: Page, button: string, link: string) {
  await page.evaluate(() => {
    Object.defineProperty(navigator.clipboard, 'writeText', { value: async (value: string) => sessionStorage.setItem('verified-copy', value) })
  })
  await page.getByRole('button', { name: button, exact: true }).click()
  await expect.poll(() => page.evaluate(() => sessionStorage.getItem('verified-copy'))).toBe(link)
}

test('本机工作台通过真实局域网发布，访客按权限预览和下载', async ({ page, browser }, info) => {
  expect(fixtureExe).toBeTruthy()
  const projectDir = join(fixtureDir, info.project.name)
  const source = join(projectDir, 'source', '交付手册.pdf')
  const output = resolve('..', 'out')
  await mkdir(output, { recursive: true })
  const mappedVolume = await mkdtemp(join(output, 'phase2-source-'))
  const mapping = join(mappedVolume, '映射目录')
  await mkdir(dirname(source), { recursive: true })
  await mkdir(mapping)
  await writeFile(join(mapping, '更新记录.txt'), 'real mapped file')
  const coverPath = join(mapping, '空间布置参考.png')
  await copyFile(join(appRoot, 'cmd', 'shareport-lite', 'tray_darwin.png'), coverPath)
  await copyFile(join(appRoot, 'testdata', 'handoff.pdf'), source)
  const data = join(projectDir, 'data')
  const running = await launch(data)
  const guest = await browser.newContext({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true })
  const external = new Set<string>()
  const owner = new URL(running.address).origin
  const workbenchOrigins = new Set([owner])
  await page.context().route('**/*', route => {
    const requested = new URL(route.request().url()).origin
    if (workbenchOrigins.has(requested)) return route.continue()
    external.add(requested)
    return route.abort()
  })
  try {
    await page.goto(running.address)
    await expect(page.getByRole('heading', { name: '发布空间', level: 1, exact: false })).toBeVisible()
    await expect(page.locator('.overview > section')).toHaveCount(2)
    await expect(page.locator('.broadcast .signal canvas')).toBeVisible()
    expect(new URL(owner).hostname).toBe('127.0.0.1')
    expect((await guest.request.get(owner + '/api/local/spaces')).status()).toBe(401)
    await expect(page.locator('.local-label .online')).toBeVisible()
    await page.getByRole('button', { name: '本机设置' }).click()
    await expect(page.getByRole('dialog').getByRole('combobox', { name: '访客地址' })).toBeVisible()
    await expect(page.getByRole('dialog').getByRole('switch')).toHaveCount(0)
    await expect(page.getByRole('dialog').getByRole('button', { name: '退出云桥lite' })).toHaveCount(0)
    await page.getByRole('dialog').getByRole('button', { name: '关闭' }).click()

    await page.locator('.page-intro').getByRole('button', { name: '新建发布空间' }).click()
    await page.getByLabel('空间名称').fill('工作坊资料')
    await page.getByLabel('空间描述').fill('活动的设计参考、物料清单和交付文件。')
    await page.getByRole('button', { name: '创建空间', exact: true }).click()
    const chooseDirectoryURL = owner + '/api/local/filesystem/choose-directory'
    expect((await guest.request.post(chooseDirectoryURL, { headers: { Origin: owner } })).status()).toBe(401)
    const directories = [[], [mapping]]
    await page.route(chooseDirectoryURL, async route => {
      expect(route.request().method()).toBe('POST')
      await route.fulfill({ json: directories.shift() })
    })
    const mapDirectory = page.getByRole('button', { name: '映射本机目录', exact: true })
    const canceledDirectory = page.waitForResponse(chooseDirectoryURL)
    await mapDirectory.click()
    await canceledDirectory
    await expect(mapDirectory).toBeEnabled()
    await expect(page.getByRole('button', { name: '映射目录', exact: true })).toHaveCount(0)
    await mapDirectory.click()
    await expect(page.getByRole('button', { name: '映射目录', exact: true })).toBeVisible()
    await page.getByRole('button', { name: '映射目录', exact: true }).click()
    await expect(page.getByText('更新记录.txt')).toBeVisible()
    await page.getByRole('button', { name: '全部文件' }).click()

    for (const name of ['项目交付', '使用手册']) {
      await page.getByRole('button', { name: '新建子目录' }).click()
      await page.getByLabel('目录名称').fill(name)
      await page.getByRole('button', { name: '创建子目录', exact: true }).click()
      await page.getByRole('button', { name, exact: true }).click()
    }
    const chooseFilesURL = owner + '/api/local/filesystem/choose-files'
    expect((await guest.request.post(chooseFilesURL, { headers: { Origin: owner }, data: { multiple: true } })).status()).toBe(401)
    // Playwright drives the workbench. The native window supplies the selected paths.
    const selections = [[], [source]]
    await page.route(chooseFilesURL, async route => {
      expect(route.request().method()).toBe('POST')
      expect(route.request().postDataJSON()).toEqual({ multiple: true })
      await route.fulfill({ json: selections.shift() })
    })
    await page.getByRole('button', { name: '添加文件' }).click()
    await expect(page.getByRole('button', { name: '添加文件' })).toBeEnabled()
    await expect(page.getByText('交付手册.pdf', { exact: true })).toHaveCount(0)
    await page.getByRole('button', { name: '添加文件' }).click()
    await expect(page.getByText('交付手册.pdf', { exact: true })).toBeVisible()
    const payload = await page.evaluateHandle(() => {
      const transfer = new DataTransfer()
      transfer.items.add(new File(['local drop contents'], '拖入说明.txt', { type: 'text/plain' }))
      transfer.items.add(new File(['separate local drop'], '拖入说明.txt', { type: 'text/plain' }))
      return transfer
    })
    const dropArea = page.getByLabel('拖入文件', { exact: true })
    await dropArea.dispatchEvent('dragover', { dataTransfer: payload })
    await expect(dropArea.getByText('松开添加文件')).toBeVisible()
    await dropArea.dispatchEvent('drop', { dataTransfer: payload })
    await expect(page.getByText('已添加 2 个文件', { exact: true })).toBeVisible()
    await expect(page.getByText('拖入说明 (2).txt', { exact: true })).toBeVisible()
    await page.getByRole('button', { name: '预览 交付手册.pdf' }).click()
    await expect.poll(() => page.getByRole('dialog').locator('img').evaluate(img => (img as HTMLImageElement).naturalWidth), { timeout: 45_000 }).toBeGreaterThan(0)
    await page.getByRole('button', { name: '关闭', exact: true }).click()
    await page.getByRole('button', { name: '空间访问设置' }).click()
    await page.getByRole('switch', { name: '要求访问密码' }).click()
    await page.getByLabel('空间访问密码').fill('发布验收密码')
    await page.getByRole('button', { name: '保存设置' }).click()
    await page.locator('.heading-buttons').getByRole('button', { name: '启动发布' }).click()

    const linkField = page.getByLabel('分享链接')
    await expect(linkField).toHaveValue(/^http:\/\/(?!127\.)/)
    const link = await linkField.inputValue()
    const alternate = new URL(link)
    alternate.hostname = '127.0.0.1'
    expect((await guest.request.get(alternate.href)).status()).toBe(200)
    expect((await guest.request.get(alternate.origin + '/api/local/status')).status()).toBe(404)
    await guest.route('**/*', route => {
      const requested = new URL(route.request().url()).origin
      if (requested === new URL(link).origin) return route.continue()
      external.add(requested)
      return route.abort()
    })
    expect((await guest.request.get(new URL(link).origin + '/api/local/status')).status()).toBe(404)
    if (prototype) {
      const reference = await browser.newPage()
      try {
        await reference.goto(prototype)
        await compareLayout(page, reference, ['.topbar-inner', '.page-intro', '.broadcast', '.inbox-overview', '.work-grid', '.space-sidebar', '.file-toolbar'])
        await reference.screenshot({ path: info.outputPath('prototype-workbench.png') })
      } finally { await reference.close() }
    }
    await page.screenshot({ path: info.outputPath('workbench.png') })
    const visitor = await guest.newPage()
    await visitor.goto(link)
    await expect(visitor.getByRole('heading', { name: '访问受保护的空间' })).toBeVisible()
    await visitor.getByLabel('访问密码').fill('错误密码')
    await visitor.getByRole('button', { name: '进入空间' }).click()
    await expect(visitor.getByRole('alert')).toHaveText('密码不正确。')
    await visitor.getByLabel('访问密码').fill('发布验收密码')
    await visitor.getByRole('button', { name: '进入空间' }).click()
    await expect.poll(() => visitor.locator('.visitor-cover img').evaluate(img => (img as HTMLImageElement).naturalWidth)).toBeGreaterThan(0)
    if (prototype) {
      const reference = await browser.newPage({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true })
      try {
        await reference.goto(new URL('/s/workshop-f4a2', prototype).toString())
        await compareLayout(visitor, reference, ['.topbar-inner', '.visitor-intro', '.visitor-cover', '.guest-files'])
        await reference.screenshot({ path: info.outputPath('prototype-mobile.png') })
        await visitor.screenshot({ path: info.outputPath('mobile-share.png') })
      } finally { await reference.close() }
    }
    await visitor.getByRole('button', { name: '映射目录', exact: true }).click()
    const mappedFile = visitor.getByRole('link', { name: '下载 更新记录.txt', exact: true })
    await expect(mappedFile).toBeVisible()
    const mappedURL = new URL((await mappedFile.getAttribute('href'))!, link).toString()
    expect(await (await guest.request.get(mappedURL)).text()).toBe('real mapped file')
    await visitor.getByRole('button', { name: '全部文件' }).click()
    await visitor.getByRole('button', { name: '项目交付', exact: true }).click()
    await visitor.getByRole('button', { name: '使用手册', exact: true }).click()
    const imported = visitor.getByRole('link', { name: '下载 拖入说明.txt', exact: true })
    const importedURL = new URL((await imported.getAttribute('href'))!, link).toString()
    expect(await (await guest.request.get(importedURL)).text()).toBe('local drop contents')
    await visitor.getByRole('button', { name: '预览 交付手册.pdf' }).click()
    await expect(visitor.getByRole('dialog').locator('img')).toBeVisible({ timeout: 45_000 })
    await expect.poll(() => visitor.getByRole('dialog').locator('img').evaluate(img => (img as HTMLImageElement).naturalWidth)).toBeGreaterThan(0)
    await visitor.screenshot({ path: info.outputPath('mobile-viewport.png') })
    await visitor.getByRole('button', { name: '关闭' }).click()
    const download = visitor.getByRole('link', { name: '下载 交付手册.pdf', exact: true })
    const fileURL = new URL((await download.getAttribute('href'))!, link).toString()
    const original = await guest.request.head(fileURL)
    expect(original.status()).toBe(200)
    expect(decodeURIComponent(original.headers()['content-disposition'].split("filename*=utf-8''")[1])).toBe('交付手册.pdf')
    const event = visitor.waitForEvent('download')
    await download.click()
    const result = await event
    expect(result.suggestedFilename()).toBe('交付手册.pdf')
    const hash = (content: Buffer) => createHash('sha256').update(content).digest('hex')
    expect(hash(await readFile((await result.path())!))).toBe(hash(await readFile(source)))
    expect((await guest.request.get(fileURL, { headers: { Range: 'bytes=0-15' } })).status()).toBe(206)

    await page.getByRole('button', { name: '管理 交付手册.pdf' }).click()
    await page.getByLabel('允许下载').uncheck()
    await page.getByRole('button', { name: '保存设置', exact: true }).click()
    await expect.poll(async () => (await guest.request.head(fileURL)).status()).toBe(403)
    await expect(download).toHaveCount(0)
    await expect(visitor.getByRole('button', { name: '预览 交付手册.pdf' })).toBeVisible()

    await page.getByRole('button', { name: '停止发布' }).click()
    await page.getByRole('dialog').getByRole('button', { name: '停止发布' }).click()
    await expect.poll(async () => (await guest.request.get(link)).status()).toBe(410)
    await page.locator('.heading-buttons').getByRole('button', { name: '启动发布' }).click()
    await expect(linkField).toHaveValue(link)
    await page.getByRole('button', { name: '空间访问设置' }).click()
    await page.getByRole('button', { name: '重新生成', exact: true }).click()
    await page.getByRole('dialog', { name: '重新生成链接' }).getByRole('button', { name: '重新生成', exact: true }).click()
    await expect(linkField).not.toHaveValue(link)
    const rotated = await linkField.inputValue()
    await expect.poll(async () => (await guest.request.get(link)).status()).toBe(404)

    await page.getByRole('dialog', { name: '空间访问设置' }).getByRole('button', { name: '关闭' }).click()
    const updated = await chooseVisitorIP(page, new URL(rotated))
    await expect(linkField).toHaveValue(updated.href)
    await expectCopiedLink(page, '复制链接', updated.href)
    expect((await guest.request.get(rotated)).status()).toBe(200)
    expect((await guest.request.get(updated.href)).status()).toBe(200)
    expect((await page.request.post(owner + '/api/local/shutdown', { headers: { Origin: owner } })).status()).toBe(202)
    await running.close()
    await expect(guest.request.get(rotated, { timeout: 3000 })).rejects.toThrow()
    const restarted = await launch(data)
    try {
      workbenchOrigins.add(new URL(restarted.address).origin)
      await page.goto(restarted.address)
      await expect(linkField).toHaveValue(new RegExp(new URL(rotated).pathname + '$'))
      const restored = new URL(await linkField.inputValue())
      expect(restored.hostname).toBe(updated.hostname)
      const api = restored.origin + restored.pathname.replace('/s/', '/api/share/')
      expect((await guest.request.get(api)).status()).toBe(401)
      await expect(page.getByRole('button', { name: '停止发布' })).toBeVisible()
    } finally { await restarted.close() }
    expect([...external]).toEqual([])
  } finally {
    await guest.close()
    await running.close()
    await unlink(join(mapping, '更新记录.txt'))
    await unlink(coverPath)
    await rmdir(mapping)
    await rmdir(mappedVolume)
  }
})

test('收件空间在服务进程终止与页面重载后续传', async ({ page, browser }, info) => {
  const projectDir = join(fixtureDir, info.project.name + '-receiving')
  await mkdir(projectDir, { recursive: true })
  const targetVolume = info.project.name === 'edge' ? resolve('..', 'out') : projectDir
  const target = await mkdtemp(join(targetVolume, 'phase3-target-'))
  const data = join(projectDir, 'data')
  const filename = '会议资料.bin'
  const content = Buffer.alloc(16 * 1024 * 1024, 41)
  const local = join(projectDir, filename)
  await writeFile(local, content)
  await writeFile(join(target, filename), 'preexisting')
  const guest = await browser.newContext({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true })
  let service = await launch(data)
  try {
    await page.goto(service.address)
    await expect(page.locator('.local-label .online')).toBeVisible()
    await page.getByRole('navigation', { name: '工作台导航' }).getByRole('button', { name: '收件空间', exact: true }).click()
    await expect(page).toHaveURL(/\/inbox$/)
    await page.locator('.page-intro').getByRole('button', { name: '新建收件空间' }).click()
    await page.getByLabel('空间名称').fill('活动素材')
    await page.getByLabel('收件密码').fill('收件测试')
    const draftTarget = join(target, '暂填目录')
    await page.getByLabel('保存目录').fill(draftTarget)
    const chooseDirectoryURL = new URL('/api/local/filesystem/choose-directory', service.address).href
    const directories = [[], [target]]
    await page.route(chooseDirectoryURL, async route => {
      expect(route.request().method()).toBe('POST')
      await route.fulfill({ json: directories.shift() })
    })
    const chooseDirectory = page.getByRole('button', { name: '选择目录', exact: true })
    const canceledDirectory = page.waitForResponse(chooseDirectoryURL)
    await chooseDirectory.click()
    await canceledDirectory
    await expect(chooseDirectory).toBeEnabled()
    await expect(page.getByLabel('保存目录')).toHaveValue(draftTarget)
    await chooseDirectory.click()
    await expect(page.getByLabel('保存目录')).toHaveValue(target)
    await expect(page.getByLabel('空间名称')).toHaveValue('活动素材')
    await expect(page.getByLabel('收件密码')).toHaveValue('收件测试')
    await page.getByRole('button', { name: '创建并启动' }).click()
    const url = page.getByRole('textbox', { name: '收件链接', exact: true })
    await expect(url).toHaveValue(/\/r\//)
    const updated = await chooseVisitorIP(page, new URL(await url.inputValue()))
    const link = updated.href
    await expect(url).toHaveValue(link)
    await expectCopiedLink(page, '复制收件链接', link)
    const origin = new URL(link).origin
    const port = new URL(link).port
    const visitor = await guest.newPage()
    let interrupted = true
    let firstResumedOffset: string | undefined
    await guest.route('**/*', async route => {
      const request = route.request()
      if (new URL(request.url()).origin !== origin) return route.abort()
      if (request.method() === 'PATCH') {
        const offset = request.headers()['upload-offset']
        if (interrupted && offset !== '0') return route.abort('internetdisconnected')
        if (!interrupted && firstResumedOffset === undefined) firstResumedOffset = offset
      }
      return route.continue()
    })
    await visitor.goto(link)
    await visitor.getByLabel('访问密码').fill('收件测试')
    await visitor.getByRole('button', { name: '进入收件空间' }).click()
    await expect(visitor.getByRole('heading', { name: '上传文件' })).toBeVisible()
    const first = visitor.waitForResponse(response => response.request().method() === 'PATCH' && response.headers()['upload-offset'] === '4194304')
    await visitor.getByLabel('选择上传文件').setInputFiles(local)
    await first
    await service.crash()
    service = await launch(data, port)
    const localOwner = new URL(service.address).origin
    await page.goto(service.address)
    await page.getByRole('navigation', { name: '工作台导航' }).getByRole('button', { name: '收件空间', exact: true }).click()
    await expect(page.getByRole('textbox', { name: '收件链接', exact: true })).toHaveValue(link)

    interrupted = false
    await visitor.goto(link)
    await visitor.getByLabel('访问密码').fill('收件测试')
    await visitor.getByRole('button', { name: '进入收件空间' }).click()
    await expect(visitor.getByText('已保存 4.0 MB，重新选择原文件后可续传。')).toBeVisible()
    // Each selection is preceded by the explicit resume action so the browser
    // can associate the chosen file with the stored upload.
    const arm = async () => {
      const chooser = visitor.waitForEvent('filechooser')
      await visitor.getByRole('button', { name: '选择原文件继续' }).click()
      return await chooser
    }
    const wrong = await arm()
    await wrong.setFiles({ name: filename, mimeType: 'application/octet-stream', buffer: Buffer.alloc(content.length, 74) })
    await expect(visitor.getByRole('alert')).toHaveText('所选文件内容不同，请重新选择原文件。')
    await (await arm()).setFiles(local)
    await expect(visitor.getByText('上传成功 · 会议资料 (2).bin')).toBeVisible({ timeout: 35_000 })
    expect(firstResumedOffset).toBe('4194304')
    const hash = (file: Buffer) => createHash('sha256').update(file).digest('hex')
    expect(hash(await readFile(join(target, '会议资料 (2).bin')))).toBe(hash(content))
    expect(await readFile(join(target, filename), 'utf8')).toBe('preexisting')
    await expect(page.getByRole('table', { name: '收件记录' }).getByText('会议资料 (2).bin')).toBeVisible()
    expect((await guest.request.get(origin + '/api/local/receivers')).status()).toBe(404)

    if (prototype) {
      const reference = await browser.newPage()
      try {
        await reference.goto(new URL('/inbox', prototype).toString())
        const selectors = ['.topbar-inner', '.page-intro', '.receiving-feature', '.receipt-tally', '.work-grid', '.space-sidebar']
        await compareLayout(page, reference, selectors)
        await reference.screenshot({ path: info.outputPath('prototype-receiving.png') })
      } finally { await reference.close() }
      const phone = await browser.newPage({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true })
      try {
        await phone.goto(new URL('/r/inbox-8a6d3b', prototype).toString())
        await compareLayout(visitor, phone, ['.visitor-intro', '.receive-only-body', '.visitor-upload-heading', '.drop-area'])
        await phone.screenshot({ path: info.outputPath('prototype-receive-visitor.png') })
      } finally { await phone.close() }
    }
    await page.screenshot({ path: info.outputPath('receiving.png') })
    await visitor.screenshot({ path: info.outputPath('receive-visitor.png') })

    const createdSpace = await page.evaluate(async origin => {
      const response = await fetch(origin + '/api/local/spaces', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: '转发布空间' }) })
      return response.status
    }, localOwner)
    expect(createdSpace).toBe(201)
    await page.getByRole('button', { name: '添加到发布空间 会议资料 (2).bin' }).click()
    await page.getByRole('button', { name: '添加文件', exact: true }).click()
    await expect(page.getByText('已添加到发布空间', { exact: true })).toBeVisible()
    await page.getByRole('navigation', { name: '工作台导航' }).getByRole('button', { name: '发布空间' }).click()
    await expect(page.getByRole('table', { name: '文件列表' }).getByText('会议资料 (2).bin')).toBeVisible()

    const workbench = page.context()
    await page.close()
    await visitor.getByLabel('选择上传文件').setInputFiles([
      { name: '补充一.txt', mimeType: 'text/plain', buffer: Buffer.from('first') },
      { name: '补充二.txt', mimeType: 'text/plain', buffer: Buffer.from('second') },
    ])
    await expect(visitor.locator('.upload-job--done')).toHaveCount(3, { timeout: 30_000 })
    expect(await readFile(join(target, '补充一.txt'), 'utf8')).toBe('first')
    expect(await readFile(join(target, '补充二.txt'), 'utf8')).toBe('second')

    const ownerPage = await workbench.newPage()
    await ownerPage.goto(localOwner + '/inbox')
    const taskDetail = ownerPage.getByRole('region', { name: '收件空间详情' })
    const receivedRow = taskDetail.getByRole('row').filter({ hasText: '补充二.txt' })
    const removeFile = receivedRow.getByRole('button', { name: '删除文件 补充二.txt' })
    const confirmFile = ownerPage.getByRole('dialog', { name: '删除收件文件' })
    await removeFile.click()
    await expect(confirmFile.getByText('补充二.txt', { exact: true })).toBeVisible()
    await confirmFile.getByRole('button', { name: '取消' }).click()
    expect(await readFile(join(target, '补充二.txt'), 'utf8')).toBe('second')
    await removeFile.click()
    await confirmFile.getByRole('button', { name: '删除文件', exact: true }).click()
    await expect(receivedRow).toHaveCount(0)
    await expect(ownerPage.getByRole('region', { name: '当前收件空间的文件总数' }).getByText('02', { exact: true })).toBeVisible()
    await expect(readFile(join(target, '补充二.txt'))).rejects.toMatchObject({ code: 'ENOENT' })
    expect(await readFile(join(target, '补充一.txt'), 'utf8')).toBe('first')

    await taskDetail.getByRole('button', { name: '编辑收件空间' }).click()
    const editor = ownerPage.getByRole('dialog', { name: '编辑收件空间' })
    await expect(editor.getByLabel('保存目录')).toHaveValue(target)
    await editor.getByLabel('空间名称').fill('活动素材归档')
    await editor.getByRole('button', { name: '保存修改' }).click()
    await expect(taskDetail.getByRole('heading', { name: '活动素材归档', exact: true })).toBeVisible()

    const openSettings = taskDetail.getByRole('button', { name: '收件空间访问设置' })
    const access = ownerPage.getByRole('dialog', { name: '收件空间访问设置' })
    const receiptLink = ownerPage.getByLabel('收件链接', { exact: true })
    await openSettings.click()
    await expect(access.getByRole('switch', { name: '要求访问密码' })).toBeChecked()
    await access.getByLabel('新的收件密码').fill('更新后的收件密码')
    await access.getByRole('button', { name: '保存设置' }).click()
    await expect(access).not.toBeVisible()
    await expect(receiptLink).toHaveValue(link)

    await openSettings.click()
    const reset = ownerPage.getByRole('dialog', { name: '重新生成收件链接' })
    const regenerate = access.getByRole('button', { name: '重新生成', exact: true })
    await regenerate.click()
    await reset.getByRole('button', { name: '取消' }).click()
    await expect(access).toBeVisible()
    await expect(receiptLink).toHaveValue(link)
    await regenerate.click()
    await reset.getByRole('button', { name: '重新生成', exact: true }).click()
    await expect(access).toBeVisible()
    await expect(receiptLink).not.toHaveValue(link)
    const newLink = await receiptLink.inputValue()
    expect((await guest.request.get(link)).status()).toBe(404)
    await visitor.goto(newLink)
    await visitor.getByLabel('访问密码').fill('更新后的收件密码')
    await visitor.getByRole('button', { name: '进入收件空间' }).click()
    await expect(visitor.getByRole('heading', { name: '上传文件' })).toBeVisible()

    const deleteDialog = ownerPage.getByRole('dialog', { name: '删除收件空间' })
    const deleteTask = access.getByRole('button', { name: '删除收件空间' })
    await deleteTask.click()
    await deleteDialog.getByRole('button', { name: '取消' }).click()
    await expect(access).toBeVisible()
    await deleteTask.click()
    await deleteDialog.getByRole('button', { name: '删除收件空间' }).click()
    await expect(taskDetail.getByRole('heading', { name: '还没有收件空间' })).toBeVisible()
    expect((await guest.request.get(newLink)).status()).toBe(404)
    expect(await readFile(join(target, '补充一.txt'), 'utf8')).toBe('first')
    await ownerPage.getByRole('navigation', { name: '工作台导航' }).getByRole('button', { name: '发布空间' }).click()
    await expect(ownerPage.getByRole('table', { name: '文件列表' }).getByText('会议资料 (2).bin')).toBeVisible()
  } finally {
    await guest.close()
    await service.close()
    const files = await import('node:fs/promises').then(fs => fs.readdir(target))
    for (const file of files) {
      if (['会议资料 (2).bin', filename, '补充一.txt', '补充二.txt'].includes(file)) await unlink(join(target, file))
    }
    if ((await import('node:fs/promises').then(fs => fs.readdir(target))).length === 0) await rmdir(target)
  }
})
