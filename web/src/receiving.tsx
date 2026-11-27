import { useEffect, useState } from 'react'
import { ChevronRight, CircleDot, Folder, Inbox, Pause, Pencil, Play, Plus, Settings2 } from 'lucide-react'
import { api, chooseLocalDirectory, errorText, visitorLink, type Entry } from './api'
import { AccessDialog, Confirmation, SettingsDialog, type ConfirmationAction, type ServiceStatus, type Space } from './dialogs'
import { Button, Dialog, DialogError, Empty, Feedback, FilePreview, FileTable, IconButton, ShareLink, State, Toast, Topbar, VisualSignal } from './ui'

const base = '/api/local/receivers'
const count = new Intl.NumberFormat('en-US', { minimumIntegerDigits: 2 })
const labels: Record<string, string> = { stopped: '已停止', offline: '网络不可用', unavailable: '保存目录不可用', running: '收件中' }

interface Receiver {
  id: string
  name: string
  description: string
  target: string
  protected: boolean
  running: boolean
  status?: string
  url?: string
  count: number
}

interface Receipt {
  id: string
  name: string
  size: number
  received: number
  target: string
  format?: string
  unavailable?: boolean
}

type Modal = { kind: 'settings' | 'new' }
  | { kind: 'edit' | 'access'; taskId: string }
  | { kind: 'confirm'; action: ConfirmationAction; taskId: string }
  | { kind: 'preview' | 'publish'; record: Entry }
  | { kind: 'delete-file'; record: Entry; path: string }

function usePolling<T>(path: string, revision: number, initial: T) {
  const [state, setState] = useState<{ path: string; items: T; error: string }>({ path, items: initial, error: '' })
  useEffect(() => {
    if (!path) return
    const control = new AbortController()
    let timer: number
    async function read() {
      try {
        const data = await api<T>(path, 'GET', undefined, control.signal)
        if (!control.signal.aborted) setState({ path, items: data, error: '' })
      } catch (error) {
        if (!control.signal.aborted) setState(current => ({ path, items: current.path === path ? current.items : initial, error: errorText(error) }))
      }
      if (!control.signal.aborted) timer = window.setTimeout(() => void read(), 2000)
    }
    void read()
    return () => { control.abort(); window.clearTimeout(timer) }
  }, [path, revision])
  return state.path === path ? state : { items: initial, error: '' }
}

const noReceivers: Receiver[] = []
const noReceipts: Receipt[] = []

export function useReceivers(revision = 0) {
  return usePolling(base, revision, noReceivers)
}

export function Receiving({ status, connectionError, onAddressChange }: {
  status: ServiceStatus; connectionError: string; onAddressChange: (status: ServiceStatus) => void
}) {
  const [revision, setRevision] = useState(0)
  const [selected, setSelected] = useState('')
  const [modal, setModal] = useState<Modal | null>(null)
  const [feedback, setFeedback] = useState<{ message: string; warning: boolean } | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [lastAddress, setLastAddress] = useState('')
  const [addressChanged, setAddressChanged] = useState(false)
  const receivers = useReceivers(revision)
  const task = receivers.items.find(item => item.id === selected) ?? receivers.items[0]
  const receiptURL = visitorLink(task?.url, status.visitorAddress)
  const dialogTask = modal && 'taskId' in modal ? receivers.items.find(item => item.id === modal.taskId) : undefined
  const tasksPath = task ? base + '/' + task.id : ''
  const recordsPath = task ? tasksPath + '/receipts' : ''
  const records = usePolling(recordsPath, revision, noReceipts)
  const state = labels[task?.status || 'stopped']
  const available = status.state === 'ready'
  const show = (next: Modal | null) => { setError(''); setModal(next) }
  const close = () => show(null)
  const newTask = () => show({ kind: 'new' })
  const showSettings = () => show({ kind: 'settings' })
  const notify = (message: string, warning = false) => setFeedback({ message, warning })
  const recordURL = (record: Entry) => recordsPath + '/' + record.id

  useEffect(() => {
    if (!feedback) return
    const timer = window.setTimeout(() => setFeedback(null), 3600)
    return () => window.clearTimeout(timer)
  }, [feedback])

  useEffect(() => {
    if (!status.visitorAddress || status.visitorAddress === lastAddress) return
    if (lastAddress) setAddressChanged(true)
    setLastAddress(status.visitorAddress)
  }, [status.visitorAddress, lastAddress])

  async function run(action: () => Promise<unknown>, message: string, inDialog = true, next: Modal | null = null) {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await action()
      show(next)
      notify(message)
      setRevision(value => value + 1)
    } catch (error) {
      if (inDialog) setError(errorText(error))
      else notify(errorText(error), true)
    } finally { setBusy(false) }
  }

  function start() {
    if (!available) { showSettings(); return }
    void run(() => api(tasksPath + '/start', 'POST'), '已启动收件', false)
  }

  function confirmAction(action: ConfirmationAction, taskId: string) {
    const path = base + '/' + taskId
    if (action === 'stop') void run(() => api(path + '/stop', 'POST'), '收件已停止')
    if (action === 'reset') void run(() => api(path + '/reset-link', 'POST'), '收件链接已更新，旧链接已失效', true, { kind: 'access', taskId })
    if (action === 'delete') void run(async () => {
      await api(path, 'DELETE')
      setSelected(current => current === taskId ? '' : current)
    }, '收件空间已删除')
  }

  const receiptEntries: Entry[] = records.items.map(item => ({
    id: item.id, name: item.name, size: item.size, modified: item.received, parent: '', kind: 'file',
    source: item.target, format: item.format, unavailable: item.unavailable, permissions: 7,
  }))

  return <>
    <Topbar online={available} settings={showSettings} receiving inbox={() => window.scrollTo(0, 0)} />
    <main className="workspace frame receiving">
      <header className="page-intro"><div><h1>收件空间<span className="hero-period" aria-hidden="true">.</span></h1><p>创建收件链接，让同一局域网的访客把文件传到本机。</p></div>
        <Button icon={Plus} variant="primary" className="new-space" onClick={newTask}>新建收件空间</Button>
      </header>
      <Feedback message={connectionError || receivers.error} warning />
      <div className="overview">
        <section className="receiving-feature" aria-label="当前收件空间">
          <div className="inbox-outline" aria-hidden="true"><Inbox strokeWidth={1.05} /></div>
          <div className="broadcast-inner">
            <div className="broadcast-top"><span className="broadcast-label"><Inbox size={17} />收件空间</span>{task && <State label={state} />}</div>
            <h2>{task?.name ?? '接收第一批文件'}</h2>
            <p>{task?.description || (task ? (task.protected ? '访客需验证收件密码。' : '持有收件链接的访客可以上传。') : '先为这次收件选定保存目录。')}</p>
            <div className="receive-link-actions">
              {receiptURL ? <ShareLink url={receiptURL} notify={notify} receiving />
                : task ? <Button icon={Play} variant="primary" onClick={task.status === 'unavailable' ? () => show({ kind: 'edit', taskId: task.id }) : start}>
                  {task.status === 'unavailable' ? '检查保存目录' : available ? '启动收件' : '查看服务状态'}</Button>
                  : <Button icon={Plus} variant="primary" onClick={newTask}>新建收件空间</Button>}
            </div>
            {addressChanged && <p role="status">局域网地址已变化，请重新发送收件链接。</p>}
          </div>
        </section>
        <section className="receipt-tally broadcast" aria-label="当前收件空间的文件总数">
          <VisualSignal /><span className="broadcast-label"><Folder size={17} />已收文件</span>
          <div className="inbox-number"><strong>{count.format(task?.count ?? 0)}</strong><span>个文件</span></div>
        </section>
      </div>
      <div className="work-grid">
        <aside className="space-sidebar" aria-label="收件空间">
          <div className="space-sidebar-heading"><h2>收件空间</h2><span className="counter">{count.format(receivers.items.length)}</span></div>
          <div className="space-items">{receivers.items.map(item => <button type="button" key={item.id} className="space-item"
            aria-pressed={item.id === task?.id} onClick={() => { close(); setSelected(item.id) }}>
            <Inbox size={19} /><div><strong>{item.name}</strong><small>{labels[item.status || 'stopped']}</small></div>
            <ChevronRight size={15} className="space-chevron" />
          </button>)}</div>
        </aside>
        <section className="space-detail" aria-label="收件空间详情">
          {task ? <>
            <div className="detail-heading">
              <div>
                <h2>{task.name}</h2>
                {task.protected && <div className="detail-summary"><span>密码访问</span></div>}
              </div>
              <div className="heading-buttons">
                <IconButton icon={Pencil} label="编辑收件空间" onClick={() => show({ kind: 'edit', taskId: task.id })} />
                <IconButton icon={Settings2} label="收件空间访问设置" onClick={() => show({ kind: 'access', taskId: task.id })} />
                <Button icon={task.running ? Pause : Play} className="run-button" disabled={busy} onClick={task.running ? () => show({ kind: 'confirm', action: 'stop', taskId: task.id }) : start}>{task.running ? '停止收件' : '启动收件'}</Button>
              </div>
            </div>
            <p className="receipt-path"><Folder size={15} />{task.target}</p>
            <Feedback message={records.error} warning />
            {receiptEntries.length ? <FileTable rows={receiptEntries} receipts preview={record => show({ kind: 'preview', record })}
              download={record => recordURL(record) + '/download'} addReceipt={record => show({ kind: 'publish', record })}
              deleteReceipt={record => show({ kind: 'delete-file', record, path: recordURL(record) })} />
              : <Empty icon={Inbox} title="还没有收到文件" detail="访客上传完成后，文件会出现在这里。" />}
          </> : <Empty icon={Inbox} title="还没有收件空间" detail="创建空间后，即可接收访客发来的文件。" />}
        </section>
      </div>
      <footer className="page-footer"><span><CircleDot size={14} />{receivers.items.filter(item => item.status === 'running').length} 个空间收件中</span><span>云桥lite · 本机工作台</span></footer>
    </main>
    <DialogError.Provider value={error}>
      {modal?.kind === 'settings' && <SettingsDialog status={status} close={close} onAddressChange={onAddressChange} />}
      {(modal?.kind === 'new' || (dialogTask && modal?.kind === 'edit')) && <ReceiverForm task={modal.kind === 'edit' ? dialogTask : undefined} available={available}
        busy={busy} close={close} mac={status.platform === 'darwin'} save={fields => {
          if (modal.kind === 'edit') void run(() => api(base + '/' + modal.taskId, 'PATCH', fields), '收件空间信息已保存')
          else void run(async () => { const created = await api<Receiver>(base, 'POST', fields); setSelected(created.id) }, available ? '收件空间已启动' : '收件空间已创建')
        }} />}
      {dialogTask && modal?.kind === 'access' && <AccessDialog target="receiver" isProtected={dialogTask.protected} busy={busy} close={close}
        password={password => void run(() => api(base + '/' + modal.taskId + '/password', 'POST', { password }), '收件访问方式已更新')}
        reset={() => show({ kind: 'confirm', action: 'reset', taskId: modal.taskId })}
        remove={() => show({ kind: 'confirm', action: 'delete', taskId: modal.taskId })} />}
      {modal?.kind === 'preview' && <FilePreview item={modal.record} url={recordURL(modal.record) + '/preview'} download={recordURL(modal.record) + '/download'} close={close} />}
      {modal?.kind === 'publish' && <PublishReceipt record={modal.record} busy={busy} close={close}
        publish={space => void run(() => api(recordURL(modal.record) + '/publish', 'POST', { space }), '已添加到发布空间')} />}
      {modal?.kind === 'delete-file' && <Dialog title="删除收件文件" close={close}>
        <p className="node-path">{modal.record.name}</p>
        <p className="dialog-copy">此操作会永久删除本机文件和这条收件记录。引用此文件的发布项将失效。</p>
        <div className="dialog-actions"><Button onClick={close}>取消</Button>
          <Button variant="danger" disabled={busy} onClick={() => void run(() => api(modal.path, 'DELETE'), '收件文件和记录已删除')}>删除文件</Button></div>
      </Dialog>}
      {dialogTask && modal?.kind === 'confirm' && <Confirmation target="receiver" action={modal.action} busy={busy}
        close={() => modal.action === 'stop' ? close() : show({ kind: 'access', taskId: modal.taskId })} confirm={() => confirmAction(modal.action, modal.taskId)} />}
    </DialogError.Provider>
    {feedback && <Toast {...feedback} close={() => setFeedback(null)} />}
  </>
}

function ReceiverForm({ task, close, available, busy, save, mac }: {
  task?: Receiver; close: () => void; available: boolean; busy: boolean; mac: boolean; save: (fields: object) => void
}) {
  const [name, setName] = useState(task?.name ?? '')
  const [target, setTarget] = useState(task?.target ?? '')
  const [description, setDescription] = useState(task?.description ?? '')
  const [password, setPassword] = useState('')
  const [picking, setPicking] = useState(false)
  const [pickerError, setPickerError] = useState('')
  async function pickTarget() {
    setPicking(true)
    setPickerError('')
    try {
      const [path] = await chooseLocalDirectory()
      if (path) setTarget(path)
    } catch (error) {
      setPickerError(errorText(error))
    } finally {
      setPicking(false)
    }
  }
  return <Dialog title={task ? '编辑收件空间' : '新建收件空间'} close={close}>
    <form className="form-stack" onSubmit={event => {
      event.preventDefault()
      if (busy || picking) return
      save({ name, target, description, ...(!task && { password: password || undefined, start: available }) })
    }}>
      <label>空间名称<input required autoFocus maxLength={36} placeholder="例如：活动照片" value={name} onChange={event => setName(event.target.value)} /></label>
      <div className="receipt-target-field">
        <label>保存目录<input required disabled={picking} value={target} onChange={event => { setTarget(event.target.value); setPickerError('') }} placeholder={mac ? "/Users/用户名/Downloads/活动照片" : "D:\\云桥收件\\活动照片"} /></label>
        <Button icon={Folder} disabled={busy || picking} onClick={() => void pickTarget()}>{picking ? '等待选择…' : '选择目录'}</Button>
      </div>
      <Feedback message={pickerError} warning />
      {!task && <label>收件密码<input type="password" autoComplete="new-password" maxLength={64}
        placeholder="选填" value={password} onChange={event => setPassword(event.target.value)} /></label>}
      <label>收件说明<textarea rows={2} maxLength={160} placeholder="选填，访客可见" value={description} onChange={event => setDescription(event.target.value)} /></label>
      <div className="dialog-actions"><Button onClick={close}>取消</Button>
        <Button type="submit" variant="primary" disabled={busy || picking || !name.trim() || !target.trim()}>{task ? '保存修改' : available ? '创建并启动' : '创建空间'}</Button></div>
    </form>
  </Dialog>
}

function PublishReceipt({ record, close, busy, publish }: { record: Entry; close: () => void; busy: boolean; publish: (id: string) => void }) {
  const [spaces, setSpaces] = useState<Space[]>([])
  const [error, setError] = useState('')
  useEffect(() => {
    const control = new AbortController()
    void api<Space[]>('/api/local/spaces', 'GET', undefined, control.signal).then(setSpaces).catch(error => {
      if (!control.signal.aborted) setError(errorText(error))
    })
    return () => control.abort()
  }, [])
  return <Dialog title="添加到发布空间" close={close}>
    <form className="form-stack" onSubmit={event => { event.preventDefault(); const id = new FormData(event.currentTarget).get('space'); if (id) publish(String(id)) }}>
      <p className="node-path">{record.name}</p>
      <Feedback message={error} warning />
      {spaces.length ? <label>发布空间<select name="space" required>{spaces.map(space => <option key={space.id} value={space.id}>{space.name}</option>)}</select></label>
        : <p className="dialog-copy">请先创建一个发布空间。</p>}
      <div className="dialog-actions"><Button onClick={close}>取消</Button><Button type="submit" variant="primary" disabled={busy || !spaces.length}>添加文件</Button></div>
    </form>
  </Dialog>
}

