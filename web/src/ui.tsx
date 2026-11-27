import { createContext, useContext, useEffect, useId, useRef, useState, type ComponentPropsWithoutRef, type ReactNode } from 'react'
import {
  ArrowDown, Check, ChevronRight, CircleAlert, CircleCheck, Copy, Download as DownloadIcon, Eye, FileImage,
  FileText, Folder, Inbox, LayoutGrid, Link2, MoreHorizontal, Plus, Radio, Settings2, Trash2, X, type LucideIcon,
} from 'lucide-react'
import { api, dateLabel, Download, errorText, fileSize, Preview, Visible, type Entry } from './api'

type ButtonProps = ComponentPropsWithoutRef<'button'> & {
  icon?: LucideIcon
  variant?: 'outline' | 'primary' | 'light' | 'solid' | 'danger'
}

export function Button({ icon: Icon, className = '', variant = 'outline', children, ...props }: ButtonProps) {
  return <button type="button" className={'button button--' + variant + ' ' + className} {...props}>
    {Icon && <Icon size={17} aria-hidden="true" />}{children}
  </button>
}

export function IconButton({ icon: Icon, label, className = '', ...props }: ComponentPropsWithoutRef<'button'> & { icon: LucideIcon; label: string }) {
  return <button type="button" className={'icon-button ' + className} title={label} aria-label={label} {...props}>
    <Icon size={17} aria-hidden="true" />
  </button>
}

export function Topbar({ online, settings, inbox, visitor, receiving }: {
  online: boolean; settings?: () => void; inbox?: () => void; visitor?: boolean; receiving?: boolean
}) {
  return <header className="topbar">
    <div className="topbar-inner frame">
      <span className="brand"><span className="brand-mark" aria-hidden="true"><i /><i /></span><span>云桥<span className="brand-lite">lite</span></span></span>
      <nav className="mode-nav" aria-label={visitor ? '访客导航' : '工作台导航'}>
        {visitor ? <button type="button" aria-current="page" onClick={() => window.scrollTo(0, 0)}>{receiving ? <Inbox size={16} /> : <Radio size={16} />}{receiving ? '收件空间' : '发布空间'}</button> : <>
          <button type="button" aria-current={!receiving ? 'page' : undefined} onClick={() => receiving ? location.assign('/') : window.scrollTo(0, 0)}><LayoutGrid size={16} />发布空间</button>
          {inbox && <button type="button" aria-current={receiving ? 'page' : undefined} onClick={inbox}><Inbox size={17} />收件空间</button>}
        </>}
      </nav>
      <div className="topbar-end">
        <span className="local-label"><i className={online ? 'online' : ''} />{visitor ? '访客视图' : '本机服务'}</span>
        {settings && <IconButton icon={Settings2} label="本机设置" className="outline-icon" onClick={settings} />}
      </div>
    </div>
  </header>
}

export function State({ label }: { label: string }) {
  const tone = label === '发布中' || label === '收件中' ? 'live' : label === '已停止' ? 'stopped' : 'warning'
  return <span className={'state state--' + tone}><i />{label}</span>
}

export function Empty({ icon: Icon = Folder, title, detail, action }: {
  icon?: LucideIcon; title: string; detail?: string; action?: ReactNode
}) {
  return <div className="empty"><span className="empty-icon"><Icon size={23} /></span><h3>{title}</h3>{detail && <p>{detail}</p>}{action}</div>
}

export const DialogError = createContext('')

export function Dialog({ title, eyebrow, wide, children, close }: {
  title: string; eyebrow?: string; wide?: boolean; children: ReactNode; close: () => void
}) {
  const error = useContext(DialogError)
  const element = useRef<HTMLDialogElement>(null)
  const id = useId()
  useEffect(() => {
    const dialog = element.current
    dialog?.showModal()
    return () => dialog?.close()
  }, [])
  return <dialog ref={element} className={wide ? 'dialog dialog--wide' : 'dialog'} aria-labelledby={id}
    onCancel={event => { event.preventDefault(); close() }} onClick={event => { if (event.target === event.currentTarget) close() }}>
    <div className="dialog-body">
      <header className="dialog-head">
        <div>{eyebrow && <div className="label">{eyebrow}</div>}<h2 id={id}>{title}</h2></div>
        <IconButton icon={X} label="关闭" onClick={close} />
      </header>
      <Feedback message={error} warning />
      {children}
    </div>
  </dialog>
}

export function Toggle({ label, checked, disabled, onChange }: { label: string; checked: boolean; disabled?: boolean; onChange: (next: boolean) => void }) {
  return <button type="button" aria-label={label} role="switch" aria-checked={checked} disabled={disabled} className="switch" onClick={() => onChange(!checked)}><span /></button>
}

export function Feedback({ message, warning = false }: { message: string; warning?: boolean }) {
  if (!message) return null
  const Icon = warning ? CircleAlert : Check
  return <p className={warning ? 'feedback feedback--warn' : 'feedback'} role={warning ? 'alert' : 'status'}><Icon size={16} />{message}</p>
}

export function Toast({ message, warning, close }: { message: string; warning?: boolean; close: () => void }) {
  const Icon = warning ? CircleAlert : CircleCheck
  return <div className={warning ? 'toast toast--warning' : 'toast'} role={warning ? 'alert' : 'status'}>
    <Icon size={18} /><span>{message}</span><IconButton icon={X} label="关闭提示" onClick={close} />
  </div>
}

export function VisualSignal() {
  const ref = useRef<HTMLCanvasElement>(null)
  useEffect(() => {
    const context = ref.current?.getContext('2d')
    if (!context) return
    context.setTransform(2, 0, 0, 2, 0, 0)
    const project = (u: number, v: number): [number, number] => {
      const pinch = 0.38 + 0.62 * Math.cos(u * Math.PI) ** 2
      const twist = Math.sin(u * Math.PI * 2) * 24
      return [u * 420 + 30 + v * (24 + u * 46), 136 + 55 * Math.cos(Math.PI * u) + v * (86 * pinch) + twist * v ** 2]
    }
    const wire = (points: [number, number][], opacity: number, width: number) => {
      context.beginPath()
      points.forEach(([x, y], index) => index ? context.lineTo(x, y) : context.moveTo(x, y))
      context.strokeStyle = 'rgba(231,241,255,' + opacity + ')'
      context.lineWidth = width
      context.stroke()
    }
    for (let line = 0; line <= 14; line++) {
      const v = (line - 7) / 7
      wire(Array.from({ length: 101 }, (_, index) => project(index / 100, v)), line % 7 === 0 ? 0.86 : 0.51, line % 7 === 0 ? 1.2 : 0.65)
    }
    for (let line = 0; line <= 26; line++) {
      wire(Array.from({ length: 31 }, (_, index) => project(line / 26, (index - 15) / 15)), line % 13 === 0 ? 0.64 : 0.33, 0.7)
    }
    const markers = [[0.21, -0.58], [0.55, 0], [0.83, 0.42]]
    markers.forEach(([u, v], index) => {
      const [x, y] = project(u, v)
      context.beginPath()
      context.arc(x, y, 3.3, 0, Math.PI * 2)
      context.fillStyle = index === 1 ? '#dafa58' : '#f5f7ff'
      context.fill()
      context.beginPath()
      context.arc(x, y, 8, 0, Math.PI * 2)
      context.strokeStyle = 'rgba(234,244,255,.5)'
      context.lineWidth = 0.75
      context.stroke()
    })
  }, [])
  return <div className="signal" aria-hidden="true"><canvas width="960" height="572" ref={ref} /><span className="signal-cross signal-cross--top">+</span><span className="signal-cross signal-cross--bottom">+</span></div>
}

export function Breadcrumb({ trail, select }: { trail: Entry[]; select: (id: string) => void }) {
  return <nav className="breadcrumb" aria-label="文件路径">
    <button type="button" aria-current={!trail.length ? 'location' : undefined} onClick={() => select('')}>全部文件</button>
    {trail.map((item, index) => <span key={item.id}>
      <ChevronRight size={13} aria-hidden="true" />
      <button type="button" onClick={() => select(item.id)} aria-current={index === trail.length - 1 ? 'location' : undefined}>{item.name}</button>
    </span>)}
  </nav>
}

function FileBadge({ item }: { item: Entry }) {
  if (item.kind !== 'file') return <span className="file-badge file-badge--folder"><Folder size={19} /></span>
  if (/\.(jpe?g|png|gif|webp)$/i.test(item.name)) return <span className="file-badge file-badge--image"><FileImage size={18} /></span>
  return <span className={'file-badge file-badge--' + (/\.pdf$/i.test(item.name) ? 'pdf' : 'text')}><FileText size={18} /></span>
}

export function FileTable({ rows, openFolder, preview, download, manage, visitor, receipts, addReceipt, deleteReceipt }: {
  rows: Entry[]; openFolder?: (entry: Entry) => void; preview: (entry: Entry) => void; download: (entry: Entry) => string
  manage?: (entry: Entry) => void; visitor?: boolean; receipts?: boolean; addReceipt?: (entry: Entry) => void
  deleteReceipt?: (entry: Entry) => void
}) {
  const ordered = [...rows].sort((first, second) => Number(second.kind !== 'file') - Number(first.kind !== 'file'))
  return <div className={receipts ? 'file-table file-table--receipts' : 'file-table'} role="table" aria-label={receipts ? '收件记录' : '文件列表'}>
    <div className="file-table-head file-row" role="row"><span role="columnheader">{receipts ? '收到的文件' : '名称'}</span><span role="columnheader">大小</span><span role="columnheader">{receipts ? '接收时间' : '更新日期'}</span><span className="visually-hidden" role="columnheader">操作</span></div>
    {ordered.map(item => {
      const folder = item.kind !== 'file'
      const canPreview = !folder && !item.unavailable && !!item.format && (!visitor || !!(item.permissions & Preview))
      const canDownload = !folder && !item.unavailable && (!visitor || !!(item.permissions & Download))
      const href = canDownload ? download(item) : undefined
      const open = folder ? openFolder : canPreview ? preview : undefined
      const restricted = item.permissions & Visible
        ? [!(item.permissions & Preview) && '禁止预览', !(item.permissions & Download) && '禁止下载'].filter(Boolean).join(' · ')
        : '访客不可见'
      return <div className="file-row" role="row" key={item.id}>
        <div className="file-main" role="cell"><FileBadge item={item} /><div className="file-main-text">
          {open ? <button type="button" className="file-name" onClick={() => open(item)}>{item.name}</button>
            : href ? <a className="file-name file-anchor" href={href}>{item.name}</a>
            : <span className="file-name">{item.name}</span>}
          {folder && item.childCount !== undefined && <span className="file-source">{!visitor && item.kind === 'folder' && '虚拟目录 · '}{item.childCount} 项</span>}
          {item.unavailable && !visitor && <span className="file-source">{receipts ? '文件不可用' : '源不可用'}</span>}
          {item.dropped && !visitor && <span className="file-source">本机副本</span>}
          {receipts && item.source && <span className="file-source" title={item.source}>{item.source}</span>}
          {manage && !folder && restricted && <span className="file-source">{restricted}</span>}
          {!folder && <span className="file-mobile-date">{dateLabel(item.modified, receipts)}</span>}
        </div></div>
        <span className="file-meta" role="cell">{folder || item.unavailable && !receipts ? '—' : fileSize(item.size)}</span>
        <span className="file-meta" role="cell">{dateLabel(item.modified, receipts)}</span>
        <div className="file-actions" role="cell">
          {folder && openFolder && <IconButton icon={ChevronRight} label={'打开 ' + item.name} onClick={() => openFolder(item)} />}
          {canPreview && <IconButton icon={Eye} label={'预览 ' + item.name} onClick={() => preview(item)} />}
          {href && <a className="icon-button file-anchor" href={href} title={'下载 ' + item.name} aria-label={'下载 ' + item.name}><DownloadIcon size={17} aria-hidden="true" /></a>}
          {manage && item.kind !== 'mapped-folder' && <IconButton icon={MoreHorizontal} label={'管理 ' + item.name} onClick={() => manage(item)} />}
          {addReceipt && !item.unavailable && <IconButton icon={Plus} label={'添加到发布空间 ' + item.name} onClick={() => addReceipt(item)} />}
          {deleteReceipt && <IconButton icon={Trash2} label={'删除文件 ' + item.name} onClick={() => deleteReceipt(item)} />}
        </div>
      </div>
    })}
  </div>
}

export function ShareLink({ url, notify, receiving }: { url: string; notify: (message: string) => void; receiving?: boolean }) {
  const input = useRef<HTMLInputElement>(null)
  async function copy() {
    try {
      await navigator.clipboard.writeText(url)
      notify('链接已复制')
    } catch {
      input.current?.select()
      notify('已选中链接，可手动复制')
    }
  }
  return <>
    <label className="copy-field"><Link2 size={17} /><input aria-label={receiving ? '收件链接' : '分享链接'} ref={input} readOnly value={url} onFocus={event => event.currentTarget.select()} /></label>
    <Button icon={Copy} variant={receiving ? 'primary' : 'light'} onClick={() => void copy()}>{receiving ? '复制收件链接' : '复制链接'}</Button>
  </>
}

export function FilePreview({ item, url, close, download, expired }: {
  item: Entry; url: string; close: () => void; download?: string; expired?: (error: unknown) => boolean
}) {
  const [pages, setPages] = useState(0)
  const [page, setPage] = useState(1)
  const [error, setError] = useState('')
  const [loaded, setLoaded] = useState(false)
  const authFailure = useRef(expired)
  authFailure.current = expired
  useEffect(() => {
    const controller = new AbortController()
    void api<{ pages: number }>(url, 'GET', undefined, controller.signal).then(info => setPages(info.pages)).catch(error => {
      if (!controller.signal.aborted && !authFailure.current?.(error)) setError(errorText(error))
    })
    return () => controller.abort()
  }, [url])
  function changePage(next: number) { setLoaded(false); setError(''); setPage(next) }

  return <Dialog title={item.name} eyebrow="文件预览" close={close} wide>
    <div className={'file-preview' + (item.format === 'pdf' ? ' file-preview--pdf' : '')}>
      <Feedback message={error} warning />
      {!loaded && !error && <p role="status">正在打开文件…</p>}
      {pages > 0 && !error && <img src={url + '/' + page} alt={pages > 1 ? '第 ' + page + ' 页' : item.name}
        onLoad={() => setLoaded(true)} onError={() => setError('此页暂时无法预览。')} />}
    </div>
    {(pages > 1 || download) && <div className="dialog-actions">
      {pages > 1 && <>
        <Button disabled={page <= 1} onClick={() => changePage(page - 1)}>上一页</Button>
        <span className="page-index mono">{page} / {pages}</span>
        <Button disabled={page >= pages} onClick={() => changePage(page + 1)}>下一页</Button>
      </>}
      {download && <a className="button button--primary file-anchor" href={download}><ArrowDown size={17} />下载原文件</a>}
    </div>}
  </Dialog>
}
