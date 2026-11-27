import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from 'react'
import { CircleCheck, HardDriveUpload, Inbox, LockKeyhole, Pause, Play, Radio, UploadCloud, WifiOff, X } from 'lucide-react'
import { api, fileSize, maxUploadFileBytes, maxUploadFileGiB, RequestError } from './api'
import { browserOwner, delay, digestFile, maxFiles, randomHex, receiveTransport, type RemoteUpload } from './receive-client'
import { Button, Empty, Feedback, Topbar, VisualSignal } from './ui'

type Task = { name: string; description: string; protected: boolean }

function message(error: unknown) {
  return error instanceof Error && error.message !== 'Failed to fetch' ? error.message : '连接已中断，可以稍后重试。'
}

export function ReceiveGuest({ token }: { token: string }) {
  const [task, setTask] = useState<Task | null>(null)
  const [owner, setOwner] = useState('')
  const [password, setPassword] = useState('')
  const [locked, setLocked] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [revision, setRevision] = useState(0)
  const endpoint = '/api/receive/' + token

  useEffect(() => {
    const controller = new AbortController()
    async function open() {
      try {
        const current = await api<Task>(endpoint, 'GET', undefined, controller.signal)
        if (!current.protected) await api(endpoint + '/session', 'POST', { password: '' }, controller.signal)
        if (!controller.signal.aborted) { setTask(current); setLocked(false); setError('') }
      } catch (error) {
        if (controller.signal.aborted) return
        setTask(null)
        setLocked(error instanceof RequestError && error.status === 401)
        setError(error instanceof RequestError && error.status === 401 ? '' : message(error))
      }
    }
    void open()
    void browserOwner(token).then(value => { if (!controller.signal.aborted) setOwner(value) }).catch(() => {
      if (!controller.signal.aborted) {
        setOwner(randomHex(32))
        setError('浏览器无法保存续传凭据，关闭页面后需要重新上传。')
      }
    })
    return () => controller.abort()
  }, [endpoint, revision, token])

  async function verify(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError('')
    try {
      await api(endpoint + '/session', 'POST', { password })
      setTask(await api<Task>(endpoint))
      setPassword('')
      setLocked(false)
    } catch (error) { setError(message(error)) }
    finally { setBusy(false) }
  }

  const authorizationChanged = useCallback((error: RequestError) => {
    setTask(null)
    setError('')
    if (error.status === 401) setRevision(value => value + 1)
    else { setLocked(false); setError(error.message) }
  }, [])

  return <>
    <Topbar visitor receiving online={!!task || locked} />
    <main className="guest frame">
      {!task ? <>
        <div className="visitor-intro visitor-intro--blocked"><VisualSignal /><div className="visitor-intro-body">
          <span className="broadcast-label"><Inbox size={17} />收件空间</span>
          <h1>{locked ? '访问受保护的收件空间' : error ? '无法打开收件链接' : '正在打开收件空间…'}</h1>
        </div></div>
        {locked ? <section className="gate"><span className="gate-icon"><LockKeyhole size={25} /></span><h2>输入访问密码</h2><p>这个收件空间受密码保护。</p>
          <form className="form-stack" onSubmit={event => { void verify(event) }}>
            <label>访问密码<input type="password" autoComplete="current-password" required value={password} onChange={event => setPassword(event.target.value)} /></label>
            <Feedback message={error} warning /><Button type="submit" variant="primary" disabled={busy}>进入收件空间</Button>
          </form>
        </section> : error && <Empty icon={WifiOff} title={error} detail="请联系收件人检查网络或获取新链接。"
          action={<Button onClick={() => setRevision(value => value + 1)}>重新打开</Button>} />}
      </> : <>
        <section className="visitor-intro">
          <VisualSignal />
          <div className="visitor-intro-body">
            <span className="broadcast-label"><Inbox size={17} />收件空间</span>
            <h1>{task.name}<span aria-hidden="true">.</span></h1>
            <p>{task.description || '把文件发送给收件人。'}</p>
          </div>
        </section>
        <div className="receive-only-body">
          <Feedback message={error} warning />
          {owner && <UploadArea token={token} owner={owner} authorizationChanged={authorizationChanged} />}
        </div>
      </>}
      <footer className="page-footer"><span><Radio size={14} />仅在局域网收件</span><span>云桥lite · 访客体验</span></footer>
    </main>
  </>
}

type Job = Omit<RemoteUpload, 'id' | 'state'> & {
  id?: string
  file?: File
  state: 'queued' | 'hashing' | 'uploading' | 'paused' | 'saving' | 'done' | 'failed' | 'canceling' | 'canceled'
  error?: string
}

function fromRemote(task: RemoteUpload): Job {
  const state = task.state === 'done' ? 'done' : task.state === 'saving' || task.state === 'receiving' && task.offset === task.size
    ? 'queued' : task.state === 'receiving' ? 'paused' : task.state === 'canceled' ? 'canceled' : 'failed'
  const error = task.state === 'expired' || task.state === 'revoked' ? '上传已过期或被撤销，请重新选择文件。'
    : task.state === 'failed' ? task.message || '文件校验或落盘失败，请重新上传。' : undefined
  return { ...task, state, error }
}

function UploadArea({ token, owner, authorizationChanged }: {
  token: string; owner: string; authorizationChanged: (error: RequestError) => void
}) {
  const transport = useMemo(() => receiveTransport(token, owner), [token, owner])
  const [jobs, setJobs] = useState<Job[]>([])
  const [error, setError] = useState('')
  const [dragged, setDragged] = useState(false)
  const input = useRef<HTMLInputElement>(null)
  const resumeInput = useRef<HTMLInputElement>(null)
  const pending = useRef<string | null>(null)
  const active = useRef(new Map<string, AbortController>())
  const patch = useCallback((id: string, change: Partial<Job>) => setJobs(rows => rows.map(row => row.request === id ? { ...row, ...change } : row)), [])

  useEffect(() => {
    const control = new AbortController()
    const runners = active.current
    void transport.list(control.signal).then(data => {
      if (!control.signal.aborted) setJobs(rows => [...rows, ...data.filter(item => !rows.some(row => row.request === item.request)).map(fromRemote)])
    }).catch(error => {
      if (control.signal.aborted) return
      if (error instanceof RequestError && [401, 404, 410].includes(error.status)) authorizationChanged(error)
      else setError(message(error))
    })
    return () => { control.abort(); for (const runner of runners.values()) runner.abort(); runners.clear() }
  }, [authorizationChanged, transport])

  useEffect(() => {
    for (const job of jobs) {
      if (active.current.size >= 2) break
      if (job.state !== 'queued' || active.current.has(job.request)) continue
      const control = new AbortController()
      const signal = control.signal
      active.current.set(job.request, control)
      async function run() {
        let id = job.id
        if (job.file) {
          patch(job.request, { state: 'hashing', error: '' })
          if (job.file.size !== job.size) throw new RequestError(422, '所选文件和原文件大小不同。')
          const hash = await digestFile(job.file, signal)
          if (job.sha256 && job.sha256 !== hash) throw new RequestError(422, '所选文件内容不同，请重新选择原文件。')
          patch(job.request, { state: 'uploading', sha256: hash })
          id = await transport.upload(job.file, { ...job, sha256: hash }, signal,
            id => { if (!signal.aborted && id) patch(job.request, { id }) },
            offset => { if (!signal.aborted) patch(job.request, { offset }) })
        }
        if (!id) throw new Error('上传任务不可用，请重新选择文件。')
        if (signal.aborted) return
        patch(job.request, { id, state: 'saving', offset: job.size })
        let result = await transport.commit(id, signal)
        while (result.state === 'saving') {
          if (!signal.aborted) patch(job.request, { error: result.message || '' })
          await delay(1000, signal)
          result = await transport.status(id, signal)
        }
        if (result.state !== 'done') throw new RequestError(410, result.message || '文件校验或落盘失败，请重新上传。')
        if (!signal.aborted) patch(job.request, { state: 'done', savedName: result.savedName, file: undefined, error: '' })
      }
      void run().catch(error => {
        if (signal.aborted) return
        if (error instanceof RequestError && error.status === 401) { authorizationChanged(error); return }
        const terminal = error instanceof RequestError && [404, 410, 413].includes(error.status)
        patch(job.request, { state: terminal ? 'failed' : 'paused', error: message(error),
          ...(error instanceof RequestError && error.status === 422 ? { file: undefined } : {}) })
      }).finally(() => {
        if (active.current.get(job.request) === control) {
          active.current.delete(job.request)
          setJobs(rows => [...rows])
        }
      })
    }
  }, [jobs, transport, patch, authorizationChanged])

  function enqueue(files: FileList | null) {
    if (!files?.length) return
    if (files.length > maxFiles) { setError('每批最多选择 20 个文件。'); return }
    setError('')
    const added: Job[] = Array.from(files, file => ({
      request: randomHex(16), name: file.name, size: file.size, offset: 0, sha256: '',
      state: file.size > maxUploadFileBytes ? 'failed' : 'queued', file: file.size > maxUploadFileBytes ? undefined : file,
      error: file.size > maxUploadFileBytes ? `单个文件不能超过 ${maxUploadFileGiB} GiB。` : '',
    }))
    setJobs(rows => [...rows, ...added])
  }

  function pause(job: Job) {
    active.current.get(job.request)?.abort()
    patch(job.request, { state: 'paused' })
  }

  function resume(job: Job) {
    if (job.file || job.id && job.offset === job.size) patch(job.request, { state: 'queued', error: '' })
    else { pending.current = job.request; resumeInput.current?.click() }
  }

  async function cancel(job: Job) {
    active.current.get(job.request)?.abort()
    patch(job.request, { state: 'canceling', error: '' })
    try {
      await transport.cancel(job.request)
      setJobs(rows => rows.filter(item => item.request !== job.request))
    } catch (error) {
      if (error instanceof RequestError && error.status === 401) { authorizationChanged(error); return }
      if (error instanceof RequestError && [404, 410].includes(error.status)) {
        setJobs(rows => rows.filter(item => item.request !== job.request))
      } else patch(job.request, { state: 'paused', error: message(error) })
    }
  }

  return <section className="visitor-upload" aria-label="上传文件给收件人">
    <div className="visitor-upload-heading"><span><Inbox size={22} /></span><div><h2>上传文件</h2><p>上传完成后，收件人可以在收件空间查看。</p></div></div>
    <div className={dragged ? 'drop-area drop-area--active' : 'drop-area'} onDragOver={event => { event.preventDefault(); setDragged(true) }} onDragLeave={() => setDragged(false)}
      onDrop={event => { event.preventDefault(); setDragged(false); enqueue(event.dataTransfer.files) }}>
      <HardDriveUpload size={33} strokeWidth={1.55} /><span>拖入文件或从设备选择</span>
      <Button icon={UploadCloud} variant="solid" onClick={() => input.current?.click()}>选择文件</Button>
      <small>可选多个文件 · 单个文件至多 {maxUploadFileGiB} GiB</small>
      <input ref={input} type="file" multiple hidden aria-label="选择上传文件" onChange={event => { enqueue(event.target.files); event.target.value = '' }} />
      <input ref={resumeInput} type="file" hidden aria-label="重新选择原文件" onChange={event => {
        const file = event.target.files?.[0]
        const id = pending.current
        event.target.value = ''
        pending.current = null
        if (file && id) patch(id, { file, state: 'queued', error: '' })
      }} />
    </div>
    <Feedback message={error} warning />
    {!!jobs.length && <ul className="upload-list" aria-label="本次上传">
      {jobs.map(job => <li key={job.request} className={'upload-job upload-job--' + job.state}>
        <div className="upload-file-name"><strong title={job.name}>{job.name}</strong><span>{fileSize(job.size)}</span></div>
        {['queued', 'paused', 'uploading'].includes(job.state) && <div className="upload-progress">
          <progress max={Math.max(1, job.size)} value={job.offset} aria-label={'上传进度 ' + job.name} />
          <span>{job.size ? Math.round(job.offset * 100 / job.size) : 0}%</span>
        </div>}
        {job.state === 'hashing' && <p className="upload-job-detail" role="status">正在校验文件…</p>}
        {job.state === 'saving' && <p className="upload-job-detail" role="status">正在保存</p>}
        {job.state === 'done' && <span className="upload-done" role="status"><CircleCheck size={15} />上传成功{job.savedName && job.savedName !== job.name ? ' · ' + job.savedName : ''}</span>}
        {job.state === 'canceling' && <p className="upload-job-detail" role="status">正在清除暂存文件…</p>}
        {job.state === 'canceled' && <p className="upload-job-detail">已取消</p>}
        {!['done', 'canceling', 'canceled'].includes(job.state) && <div className="upload-job-actions">
          {['queued', 'hashing', 'uploading'].includes(job.state) && <Button icon={Pause} onClick={() => pause(job)}>暂停上传</Button>}
          {job.state === 'paused' && <Button icon={Play} onClick={() => resume(job)}>{job.file || job.id && job.offset === job.size ? '继续上传' : '选择原文件继续'}</Button>}
          <Button icon={X} onClick={() => void cancel(job)}>{job.state === 'failed' ? '移除' : '取消上传'}</Button>
        </div>}
        {job.state === 'paused' && !job.file && job.offset < job.size && <p className="upload-job-detail">已保存 {fileSize(job.offset)}，重新选择原文件后可续传。</p>}
        {job.error && <p className="upload-fail" role="alert">{job.error}</p>}
      </li>)}
    </ul>}
  </section>
}
