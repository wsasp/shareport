import { useEffect, useRef, useState, type DragEvent } from 'react'
import { createRoot } from 'react-dom/client'
import { ChevronRight, CircleDot, FilePlus2, Folder, FolderOpen, FolderPlus, Inbox, Pause, Pencil, Play, Plus, Radio, Search, Settings2, UploadCloud, X } from 'lucide-react'
import '@fontsource-variable/manrope/wght.css'
import '@fontsource/ibm-plex-mono/400.css'
import { api, chooseLocalDirectory, errorText, importDroppedFile, listPath, maxUploadFileGiB, RequestError, visitorLink, type Entry, type Listing } from './api'
import { AccessDialog, Confirmation, Editor, NodeDialog, SettingsDialog, type Modal, type ServiceStatus, type Space } from './dialogs'
import { Receiving, useReceivers } from './receiving'
import { Breadcrumb, Button, Dialog, DialogError, Empty, Feedback, FilePreview, FileTable, IconButton, ShareLink, State, Toast, Topbar, VisualSignal } from './ui'
import './styles.css'

const spaceStatus: Record<string, string> = {
  stopped: '已停止', offline: '网络不可用', running: '发布中',
  partial: '部分源不可用', 'link-unavailable': '链接不可用',
}
const count = new Intl.NumberFormat('en-US', { minimumIntegerDigits: 2 })

async function bootstrap() {
  const token = new URLSearchParams(location.hash.slice(1)).get('bootstrap')
  if (!token) return
  history.replaceState(null, '', location.pathname)
  await api('/api/local/session', 'POST', { bootstrap: token })
}

function App() {
  const [status, setStatus] = useState<ServiceStatus | null>(null)
  const [error, setError] = useState('')
  const [probeMessage, setProbeMessage] = useState('')
  const statusRevision = useRef(0)
  useEffect(() => {
    const controller = new AbortController()
    let timer: number
    async function refresh() {
      const revision = statusRevision.current
      try {
        const next = await api<ServiceStatus>('/api/local/status', 'GET', undefined, controller.signal)
        if (!controller.signal.aborted && revision === statusRevision.current) {
          setStatus(next)
          setError('')
        }
      } catch (error) {
        if (!controller.signal.aborted) setError(errorText(error))
      }
      if (!controller.signal.aborted) timer = window.setTimeout(() => void refresh(), 1500)
    }
    void bootstrap().catch(() => {}).then(refresh)
    return () => { controller.abort(); window.clearTimeout(timer) }
  }, [])
  if (!status || status.fileName) return <>
    <Topbar online={status?.state === 'ready'} />
    <main className="workspace frame">
      <header className="page-intro"><div><h1>本机工作台<span className="hero-period">.</span></h1></div></header>
      {error ? <Feedback message={error} warning /> : !status ? <p role="status">正在连接本机服务…</p> :
        <section className="broadcast"><VisualSignal /><div className="broadcast-inner">
          <span className="broadcast-label"><Radio size={17} />{status.platform === 'darwin' ? 'macOS' : 'Windows'} 技术验证</span>
          <h2>{status.fileName}</h2><p>{status.message}</p>
          {status.shareUrl && <div className="broadcast-actions"><ShareLink url={status.shareUrl} notify={setProbeMessage} /></div>}
        </div></section>}
    </main>
    {probeMessage && <Toast message={probeMessage} close={() => setProbeMessage('')} />}
  </>
  const onAddressChange = (next: ServiceStatus) => {
    statusRevision.current++
    setStatus(next)
  }
  return location.pathname === '/inbox'
    ? <Receiving status={status} connectionError={error} onAddressChange={onAddressChange} />
    : <Workspace status={status} connectionError={error} onAddressChange={onAddressChange} />
}

function Workspace({ status, connectionError, onAddressChange }: {
  status: ServiceStatus; connectionError: string; onAddressChange: (status: ServiceStatus) => void
}) {
  const receivers = useReceivers().items
  const [spaces, setSpaces] = useState<Space[]>([])
  const [selected, setSelected] = useState('')
  const [parent, setParent] = useState('')
  const [query, setQuery] = useState('')
  const [listing, setListing] = useState<Listing | null>(null)
  const [modal, setModal] = useState<Modal | null>(null)
  const [error, setError] = useState('')
  const [listingError, setListingError] = useState('')
  const [feedback, setFeedback] = useState<{ message: string; warning: boolean } | null>(null)
  const [addressChanged, setAddressChanged] = useState(false)
  const [lastAddress, setLastAddress] = useState('')
  const [revision, setRevision] = useState(0)
  const [acting, setActing] = useState(false)
  const [dialogError, setDialogError] = useState('')
  const [selecting, setSelecting] = useState<'file' | 'mount' | null>(null)
  const [dragging, setDragging] = useState(false)
  const [importStatus, setImportStatus] = useState('')
  const importing = useRef(false)
  const space = spaces.find(item => item.id === selected) || spaces[0]
  const shareURL = visitorLink(space?.shareUrl, status.visitorAddress)
  const currentStatus = space ? spaceStatus[space.status || 'stopped'] : ''
  const base = space ? '/api/local/spaces/' + space.id : ''
  const folder = listing?.trail.at(-1)
  const canOrganize = parent === '' || folder?.kind === 'folder'
  const close = () => { setDialogError(''); setModal(null) }
  const show = (next: Modal) => { setDialogError(''); setModal(next) }
  const notify = (message: string, warning = false) => setFeedback({ message, warning })
  const reload = () => setRevision(value => value + 1)
  const showSettings = () => show({ kind: 'settings' })
  const showInbox = () => location.assign('/inbox')
  const newSpace = () => show({ kind: 'new' })
  const fileURL = (item: Entry) => base + '/nodes/' + encodeURIComponent(item.id)
  const downloadURL = (item: Entry) => fileURL(item) + '/download'

  useEffect(() => {
    if (!feedback) return
    const timer = window.setTimeout(() => setFeedback(null), 3600)
    return () => window.clearTimeout(timer)
  }, [feedback])

  useEffect(() => {
    function preventOpeningFile(event: globalThis.DragEvent) {
      if (event.dataTransfer?.types.includes('Files')) event.preventDefault()
    }
    window.addEventListener('dragover', preventOpeningFile)
    window.addEventListener('drop', preventOpeningFile)
    return () => {
      window.removeEventListener('dragover', preventOpeningFile)
      window.removeEventListener('drop', preventOpeningFile)
    }
  }, [])

  useEffect(() => {
    const address = status.visitorAddress
    if (!address) return
    if (lastAddress && lastAddress !== address) setAddressChanged(true)
    if (lastAddress !== address) setLastAddress(address)
  }, [status.visitorAddress, lastAddress])

  useEffect(() => {
    const controller = new AbortController()
    let timer: number
    async function refresh() {
      try {
        setSpaces(await api<Space[]>('/api/local/spaces', 'GET', undefined, controller.signal))
        setError('')
      } catch (error) {
        if (!controller.signal.aborted) setError(errorText(error))
      }
      if (!controller.signal.aborted) timer = window.setTimeout(() => void refresh(), 2500)
    }
    void refresh()
    return () => { controller.abort(); window.clearTimeout(timer) }
  }, [revision, status.visitorAddress])

  useEffect(() => {
    if (!base) return
    const controller = new AbortController()
    let timer: number
    async function refresh() {
      try {
        setListing(await api<Listing>(listPath(base + '/nodes', parent, query), 'GET', undefined, controller.signal))
        setListingError('')
      } catch (error) {
        if (!controller.signal.aborted) setListingError(errorText(error))
        if (!controller.signal.aborted && parent && error instanceof RequestError && error.status === 404) {
          setListing(null)
          setParent('')
        }
      }
      if (!controller.signal.aborted) timer = window.setTimeout(() => void refresh(), 2000)
    }
    void refresh()
    return () => { controller.abort(); window.clearTimeout(timer) }
  }, [base, parent, query, revision])

  function navigate(id: string) {
    if (id !== parent) setListing(null)
    setParent(id)
    setQuery('')
    setListingError('')
  }

  async function perform(operation: () => Promise<unknown>, message = '', fromDialog = true, next: Modal | null = null) {
    if (acting) return
    setActing(true)
    setFeedback(null)
    setDialogError('')
    try {
      await operation()
      setModal(next)
      if (message) notify(message)
    } catch (error) {
      if (fromDialog) setDialogError(errorText(error))
      else notify(errorText(error), true)
    } finally {
      setActing(false)
      reload()
    }
  }

  async function chooseSources(kind: 'file' | 'mount', relocate?: Entry) {
    if (selecting) return
    setSelecting(kind)
    try {
      const paths = kind === 'mount'
        ? await chooseLocalDirectory()
        : await api<string[]>('/api/local/filesystem/choose-files', 'POST', { multiple: !relocate })
      if (!paths.length) return
      if (relocate) {
        await api(fileURL(relocate), 'PATCH', { source: paths[0] })
        setModal(current => current?.kind === 'manage' && current.item.id === relocate.id ? null : current)
        notify('已更新发布源')
        return
      }
      if (kind === 'mount') {
        await api(base + '/nodes', 'POST', { source: paths[0], parent, kind })
        notify('已映射本机目录')
        return
      }
      let added = 0
      const failures: string[] = []
      for (const source of paths) {
        try {
          await api(base + '/nodes', 'POST', { source, parent, kind })
          added++
        } catch (error) {
          failures.push(source.split('\\').at(-1) + ' · ' + errorText(error))
        }
      }
      notify('已添加 ' + added + ' 个文件' + (failures.length ? '。' + failures.length + ' 个失败，' + failures[0] : ''), !!failures.length)
    } catch (error) {
      notify(errorText(error), true)
    } finally {
      setSelecting(null)
      reload()
    }
  }

  function dragOver(event: DragEvent<HTMLDivElement>) {
    if (!event.dataTransfer.types.includes('Files')) return
    event.preventDefault()
    const allowed = canOrganize && !importing.current
    event.dataTransfer.dropEffect = allowed ? 'copy' : 'none'
    if (allowed) setDragging(true)
  }

  async function dropFiles(event: DragEvent<HTMLDivElement>) {
    event.preventDefault()
    setDragging(false)
    const transfer = event.dataTransfer
    if (!transfer.types.includes('Files')) return
    if (!canOrganize) { notify('请把文件拖入空间根目录或虚拟子目录。', true); return }
    if (importing.current) { notify('正在导入文件，请稍后再拖入。', true); return }
    const fileItems = Array.from(transfer.items).filter(item => item.kind === 'file')
    const files: File[] = []
    let directories = 0
    if (fileItems.length) {
      for (const item of fileItems) {
        if (item.webkitGetAsEntry?.()?.isDirectory) { directories++; continue }
        const file = item.getAsFile()
        if (file) files.push(file)
      }
    } else files.push(...Array.from(transfer.files))
    if (!files.length) {
      notify(directories ? '请用「映射本机目录」添加目录。' : '未读取到可导入的文件。', true)
      return
    }

    importing.current = true
    setQuery('')
    let added = 0
    const failures: string[] = []
    try {
      for (const [index, file] of files.entries()) {
        setImportStatus('正在导入 ' + (index + 1) + ' / ' + files.length)
        try {
          await importDroppedFile(base, parent, file)
          added++
        } catch (error) { failures.push(file.name + ' · ' + errorText(error)) }
      }
      const details = ['已添加 ' + added + ' 个文件']
      if (failures.length) details.push(failures.length + ' 个失败，' + failures[0])
      if (directories) details.push('目录请用「映射本机目录」添加')
      notify(details.join('。'), !!(failures.length || directories))
    } finally {
      importing.current = false
      setImportStatus('')
      reload()
    }
  }

  function changeRunning() {
    if (!space) return
    if (space.running) { show({ kind: 'confirm', action: 'stop' }); return }
    if (status.state !== 'ready') { showSettings(); return }
    void perform(() => api(base + '/start', 'POST'), '空间已发布', false)
  }

  function confirmAction(action: 'stop' | 'delete' | 'reset') {
    if (action === 'stop') void perform(() => api(base + '/stop', 'POST'), '发布已停止')
    if (action === 'reset') void perform(() => api(base + '/reset-link', 'POST'), '链接已更新，旧链接已失效', true, { kind: 'access' })
    if (action === 'delete') void perform(async () => { await api(base, 'DELETE'); setSelected(''); navigate('') }, '空间已删除')
  }

  return <>
    <Topbar online={status.state === 'ready'} settings={showSettings} inbox={showInbox} />
    <main className="workspace frame">
      <header className="page-intro">
        <div><h1>发布空间<span className="hero-period" aria-hidden="true">.</span></h1><p>把本机文件和目录分享给同一局域网内的访客。</p></div>
        <Button icon={Plus} variant="primary" className="new-space" onClick={newSpace}>新建发布空间</Button>
      </header>

      <Feedback message={connectionError || error} warning />
      <div className="overview">
        <section className="broadcast" aria-label="当前分享">
          <VisualSignal />
          <div className="broadcast-inner">
            <div className="broadcast-top"><span className="broadcast-label"><Radio size={17} />局域网分享</span>{space && <State label={currentStatus} />}</div>
            <h2>{space?.name ?? '创建你的第一个空间'}</h2>
            <p>{space?.description || (space ? '通过空间链接打开发布内容。' : '创建空间后添加本机文件。')}</p>
            {space ? <div className="broadcast-actions">
              {shareURL ? <ShareLink url={shareURL} notify={notify} /> :
                <Button icon={space.running ? Settings2 : Play} variant="light" onClick={space.running ? showSettings : changeRunning}>{space.running ? '查看服务状态' : '启动发布'}</Button>}
            </div> : <Button icon={Plus} variant="light" onClick={newSpace}>新建发布空间</Button>}
            {addressChanged && <div className="address-change" role="status">局域网地址已变化，请重新发送当前分享链接。<IconButton icon={X} label="关闭地址提示" onClick={() => setAddressChanged(false)} /></div>}
          </div>
        </section>
        <section className="inbox-overview" aria-label="收件空间概览">
          <div className="inbox-outline" aria-hidden="true"><Inbox strokeWidth={1.05} /></div>
          <div className="inbox-top"><span><Inbox size={19} />收件空间</span><span className="inbox-label">{receivers.length} 个空间</span></div>
          <div className="inbox-number"><strong>{count.format(receivers.reduce((sum, item) => sum + item.count, 0))}</strong><span>个已收文件</span></div>
          <Button variant="solid" icon={Inbox} onClick={showInbox}>打开收件空间</Button>
        </section>
      </div>

      <div className="work-grid">
        <aside className="space-sidebar" aria-label="发布空间">
          <div className="space-sidebar-heading"><h2>发布空间</h2><span className="counter">{count.format(spaces.length)}</span></div>
          <div className="space-items">
            {spaces.map(item => <button type="button" className="space-item" key={item.id} aria-pressed={item.id === space?.id}
              onClick={() => { if (item.id !== space?.id) setListing(null); setSelected(item.id); navigate(''); setFeedback(null) }}>
              <Folder size={19} /><div><strong>{item.name}</strong><small>{spaceStatus[item.status || 'stopped']}</small></div>
              <ChevronRight size={15} className="space-chevron" />
            </button>)}
          </div>
        </aside>
        <section className="space-detail" aria-label="空间详情">
          {space ? <>
            <div className="detail-heading">
              <div><h2>{space.name}</h2><div className="detail-summary"><span>{listing?.totalFiles ?? 0} 个发布文件</span><span>{space.protected ? '密码访问' : '持链接访问'}</span></div></div>
              <div className="heading-buttons">
                <IconButton icon={Pencil} label="编辑空间" onClick={() => show({ kind: 'edit' })} />
                <IconButton icon={Settings2} label="空间访问设置" onClick={() => show({ kind: 'access' })} />
                <Button icon={space.running ? Pause : Play} className="run-button" disabled={acting} onClick={changeRunning}>{space.running ? '停止发布' : '启动发布'}</Button>
              </div>
            </div>
            <div className="content-panel" onDragOver={dragOver} onDragLeave={event => {
              if (!(event.relatedTarget instanceof Node) || !event.currentTarget.contains(event.relatedTarget)) setDragging(false)
            }} onDrop={event => { void dropFiles(event) }}>
              <div className="file-toolbar">
                <Breadcrumb trail={listing?.trail || []} select={navigate} />
                <div className="toolbar-actions">
                  <label className="search"><Search size={16} /><input aria-label="搜索当前目录" value={query} onChange={event => setQuery(event.target.value)} placeholder="搜索文件" />
                    {query && <IconButton icon={X} label="清空搜索" onClick={() => setQuery('')} />}</label>
                  <IconButton icon={FolderOpen} label="映射本机目录" className="outline-icon" disabled={!canOrganize || !!selecting} aria-busy={selecting === 'mount'} onClick={() => void chooseSources('mount')} />
                  <Button icon={FolderPlus} disabled={!canOrganize} onClick={() => show({ kind: 'folder' })}>新建子目录</Button>
                  <Button icon={FilePlus2} className="add-files" disabled={!canOrganize || !!selecting} onClick={() => void chooseSources('file')}>{selecting === 'file' ? '等待选择…' : '添加文件'}</Button>
                </div>
              </div>
              {canOrganize && <div className={dragging ? 'publish-drop publish-drop--active' : 'publish-drop'} aria-label="拖入文件">
                <UploadCloud size={18} aria-hidden="true" />
                <strong>{dragging ? '松开添加文件' : '拖入文件'}</strong>
                <span>{importStatus ? <span role="status">{importStatus}</span> : `保存本机副本 · 单个文件至多 ${maxUploadFileGiB} GiB`}</span>
              </div>}
              <Feedback message={listingError} warning />
              {listing?.items.length ? <FileTable rows={listing.items} openFolder={item => navigate(item.id)} preview={item => show({ kind: 'preview', item })}
                download={downloadURL} manage={item => show({ kind: 'manage', item })} />
                : !listingError && <Empty icon={query ? Search : FolderOpen}
                  title={!listing ? '正在读取目录…' : query ? '没有找到文件' : '还没有文件'}
                  detail={listing ? query ? '试试其他文件名。' : '添加本机文件或目录，访客即可在这个空间中浏览。' : undefined} />}
            </div>
          </> : <Empty icon={FolderPlus} title="还没有发布空间" action={<Button icon={Plus} variant="primary" onClick={newSpace}>新建发布空间</Button>} />}
        </section>
      </div>
      <footer className="page-footer"><span><CircleDot size={14} />{spaces.filter(item => !!item.shareUrl).length} 个空间发布中</span><span>云桥lite · 本机工作台</span></footer>
    </main>
    {modal && <DialogError.Provider value={dialogError}>
      {modal.kind === 'settings' && <SettingsDialog status={status} close={close} onAddressChange={onAddressChange} />}
      {modal.kind === 'new' && <Editor kind="new" close={close} save={(name, description) =>
        void perform(async () => { const added = await api<Space>('/api/local/spaces', 'POST', { name, description }); setSelected(added.id); navigate('') }, '空间已创建')} />}
      {space && modal.kind === 'edit' && <Editor kind="edit" initial={space} close={close}
        save={(name, description) => void perform(() => api(base, 'PATCH', { name, description }), '空间信息已保存')} />}
      {space && modal.kind === 'folder' && <Editor kind="folder" close={close}
        save={name => void perform(() => api(base + '/nodes', 'POST', { name, parent, kind: 'folder' }), '虚拟子目录已创建')} />}
      {space && modal.kind === 'access' && <AccessDialog isProtected={space.protected} busy={acting} close={close}
        password={password => void perform(() => api(base + '/password', 'POST', { password }), '访问方式已更新')}
        reset={() => show({ kind: 'confirm', action: 'reset' })}
        remove={() => show({ kind: 'confirm', action: 'delete' })} />}
      {space && modal.kind === 'confirm' && <Confirmation action={modal.action} busy={acting}
        close={() => modal.action === 'stop' ? close() : show({ kind: 'access' })} confirm={() => confirmAction(modal.action)} />}
      {space && modal.kind === 'manage' && <NodeDialog item={modal.item} base={base} close={close} selectingSource={!!selecting}
        save={input => void perform(() => api(fileURL(modal.item), 'PATCH', input), '发布引用已更新')}
        remove={() => show({ kind: 'remove', item: modal.item })}
        relocate={() => void chooseSources(modal.item.kind === 'mount' ? 'mount' : 'file', modal.item)} />}
      {space && modal.kind === 'remove' && <Dialog title="移除发布引用" close={() => show({ kind: 'manage', item: modal.item })}>
        <p className="dialog-copy">此发布引用及其中的发布项目会被移除，源文件仍保留。</p>
        <div className="dialog-actions"><Button onClick={() => show({ kind: 'manage', item: modal.item })}>取消</Button>
          <Button variant="danger" disabled={acting} onClick={() => void perform(() => api(fileURL(modal.item), 'DELETE'), '已移除发布引用')}>移除引用</Button></div>
      </Dialog>}
      {space && modal.kind === 'preview' && <FilePreview item={modal.item} url={fileURL(modal.item) + '/preview'} download={downloadURL(modal.item)} close={close} />}
    </DialogError.Provider>}
    {feedback && <Toast {...feedback} close={() => setFeedback(null)} />}
  </>
}

createRoot(document.getElementById('root')!).render(<App />)
