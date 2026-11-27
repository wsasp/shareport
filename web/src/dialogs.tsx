import { useEffect, useState } from 'react'
import { LockKeyhole, RefreshCw, Trash2 } from 'lucide-react'
import { api, Download, errorText, Preview, Visible, type Entry } from './api'
import { Button, Dialog, Feedback, Toggle } from './ui'

export interface Space {
  id: string
  name: string
  description: string
  running: boolean
  protected: boolean
  shareUrl?: string
  status?: string
}

export interface ServiceStatus {
  platform?: 'windows' | 'darwin'
  state: 'disabled' | 'checking' | 'paused' | 'ready'
  message: string
  visitorAddress?: string
  visitorAddresses?: string[]
  preferredVisitorIP?: string
  fileName?: string
  shareUrl?: string
}

export type Modal = { kind: 'settings' | 'new' | 'edit' | 'access' | 'folder' }
  | { kind: 'manage' | 'preview' | 'remove'; item: Entry }
  | { kind: 'confirm'; action: ConfirmationAction }

export type ConfirmationAction = 'stop' | 'reset' | 'delete'
type AccessTarget = 'space' | 'receiver'

export function SettingsDialog({ status, close, onAddressChange }: {
  status: ServiceStatus; close: () => void; onAddressChange: (status: ServiceStatus) => void
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const addresses = (status.visitorAddresses ?? []).map(address => new URL(address).hostname)
  const preferred = status.preferredVisitorIP ?? ''
  const current = status.visitorAddress ? new URL(status.visitorAddress).hostname : ''
  const unavailable = preferred && !addresses.includes(preferred)

  async function selectAddress(ip: string) {
    setBusy(true)
    setError('')
    try {
      onAddressChange(await api<ServiceStatus>('/api/local/settings/visitor-address', 'PUT', { ip }))
    } catch (error) {
      setError(errorText(error))
    } finally {
      setBusy(false)
    }
  }

  return <Dialog title="本机设置" close={close}>
    <div className="form-stack">
      <label>访客地址<select value={preferred} disabled={busy || (!addresses.length && !preferred)} onChange={event => void selectAddress(event.target.value)}>
        <option value="">{!preferred && current ? '自动选择（' + current + '）' : '自动选择'}</option>
        {unavailable && <option value={preferred} disabled>{preferred}（暂不可用）</option>}
        {addresses.map(ip => <option key={ip} value={ip}>{ip}</option>)}
      </select></label>
      <p className="dialog-copy">发布空间和收件链接使用这里选择的 IP。</p>
      {unavailable && current && <p role="status" className="dialog-copy">当前临时使用 {current}。</p>}
      {!addresses.length && <p role="status" className="dialog-copy">{status.message}</p>}
      <Feedback message={error} warning />
    </div>
  </Dialog>
}

export function Editor({ kind, initial, close, save }: {
  kind: 'new' | 'edit' | 'folder'; initial?: Space; close: () => void
  save: (name: string, description: string) => void
}) {
  const [name, setName] = useState(initial?.name || '')
  const [description, setDescription] = useState(initial?.description || '')
  const folder = kind === 'folder'
  const title = folder ? '新建虚拟子目录' : kind === 'edit' ? '编辑空间' : '新建发布空间'
  return <Dialog close={close} title={title}>
    <form className="form-stack" onSubmit={event => { event.preventDefault(); save(name.trim(), description) }}>
      <label>{folder ? '目录名称' : '空间名称'}<input autoFocus required maxLength={folder ? 64 : 255} placeholder={folder ? undefined : '例如：工作坊资料'}
        value={name} onChange={event => setName(event.target.value)} /></label>
      {folder ? <p className="dialog-copy">用于组织空间内的文件引用。</p>
        : <label>空间描述 <span className="muted">选填</span><textarea rows={3} maxLength={2000} placeholder="会显示在访客页面" value={description} onChange={event => setDescription(event.target.value)} /></label>}
      <div className="dialog-actions"><Button onClick={close}>取消</Button><Button variant="primary" type="submit" disabled={!name.trim()}>
        {folder ? '创建子目录' : kind === 'edit' ? '保存修改' : '创建空间'}
      </Button></div>
    </form>
  </Dialog>
}

export function AccessDialog({ target = 'space', isProtected, busy, close, password, reset, remove }: {
  target?: AccessTarget; isProtected: boolean; busy: boolean
  close: () => void; password: (value: string) => void; reset: () => void; remove: () => void
}) {
  const [protectedMode, setProtectedMode] = useState(isProtected)
  const [value, setValue] = useState('')
  const receiving = target === 'receiver'
  const passwordLabel = receiving ? '收件密码' : '空间访问密码'
  const deleteLabel = receiving ? '删除收件空间' : '删除空间'
  return <Dialog title={receiving ? '收件空间访问设置' : '空间访问设置'} close={close}>
    <form className="policy" onSubmit={event => { event.preventDefault(); if (!busy) password(protectedMode ? value : '') }}>
      <div className="setting-row"><span className="setting-icon"><LockKeyhole size={20} /></span>
        <div><h3>访问密码</h3><p>启用后，访客需要先输入密码。</p></div><Toggle label="要求访问密码" checked={protectedMode} onChange={setProtectedMode} /></div>
      {protectedMode && <label className="policy-field">{isProtected ? '新的' + passwordLabel : passwordLabel}<input type="password"
        autoComplete="new-password" required maxLength={receiving ? 64 : 256} value={value} onChange={event => setValue(event.target.value)} /></label>}
      <div className="policy-save"><Button variant="primary" type="submit" disabled={busy || (protectedMode ? !value : !isProtected)}>保存设置</Button></div>
      <div className="setting-row setting-row--bottom"><span className="setting-icon"><RefreshCw size={19} /></span>
        <div><h3>{receiving ? '重新生成收件链接' : '重新生成分享链接'}</h3><p>{receiving ? '旧收件链接和未完成的上传将失效。' : '旧分享链接立即失效。'}</p></div>
        <Button disabled={busy} onClick={reset}>重新生成</Button></div>
      <div className="setting-row setting-row--bottom"><span className="setting-icon"><Trash2 size={19} /></span>
        <div><h3>{deleteLabel}</h3><p>{receiving ? '移除空间和收件记录，保留已接收的文件。' : '将移除空间及发布引用。'}</p></div>
        <Button variant="danger" disabled={busy} onClick={remove}>{deleteLabel}</Button></div>
    </form>
  </Dialog>
}

export function NodeDialog({ item, base, close, save, remove, relocate, selectingSource }: {
  item: Entry; base: string; close: () => void; selectingSource: boolean
  save: (input: object) => void; remove: () => void; relocate: () => void
}) {
  const mapped = item.id.startsWith('m-')
  const [name, setName] = useState(item.name)
  const [parent, setParent] = useState(item.parent)
  const [permission, setPermission] = useState(item.permissions)
  const [folders, setFolders] = useState<Entry[]>([])
  useEffect(() => {
    if (mapped) return
    const controller = new AbortController()
    void api<Entry[]>(base + '/nodes?folders=1', 'GET', undefined, controller.signal).then(setFolders).catch(() => {})
    return () => controller.abort()
  }, [base, mapped])
  function folderLabel(folder: Entry) {
    const names = [folder.name]
    let id = folder.parent
    while (id) {
      const ancestor = folders.find(node => node.id === id)
      if (!ancestor) break
      names.unshift(ancestor.name)
      id = ancestor.parent
    }
    return names.join(' / ')
  }
  function isTarget(folder: Entry) {
    let candidate: Entry | undefined = folder
    while (candidate) {
      if (candidate.id === item.id) return false
      const ancestor: string = candidate.parent
      candidate = folders.find(node => node.id === ancestor)
    }
    return true
  }
  const targets = folders.filter(isTarget)
  const changed = name.trim() !== item.name || parent !== item.parent || permission !== item.permissions
  return <Dialog title={item.kind === 'file' ? '文件设置与权限' : '管理目录'} close={close}>
    <form className="form-stack" onSubmit={event => {
      event.preventDefault()
      const input: Record<string, string | number> = {}
      if (!mapped) { input.name = name; input.parent = parent }
      if (item.kind === 'file') input.permissions = permission
      save(input)
    }}>
      <label>展示名称<input required readOnly={mapped} maxLength={255} value={name} onChange={event => setName(event.target.value)} /></label>
      {item.dropped ? <p className="node-path">拖入的本机副本</p> : item.source && <p className="node-path mono">{item.source}</p>}
      {!mapped && targets.length > 0 && <label>移动到<select value={parent} onChange={event => setParent(event.target.value)}>
        <option value="">空间根目录</option>
        {targets.map(folder => <option value={folder.id} key={folder.id}>{folderLabel(folder)}</option>)}
      </select></label>}
      {item.kind === 'file' && <fieldset className="access-matrix">
        <legend>访客权限</legend>
        {([[Visible, '访客可见'], [Preview, '允许预览'], [Download, '允许下载']] as const).map(([bit, label]) => <label className="policy-checkbox" key={bit}>
          <input type="checkbox" disabled={bit !== Visible && !(permission & Visible)} checked={!!(permission & bit)}
            onChange={event => setPermission(event.target.checked ? permission | bit : permission & ~bit)} />{label}
        </label>)}
        {!(permission & Visible) && <small>隐藏后，访客无法访问该文件。</small>}
      </fieldset>}
      <div className="dialog-actions node-actions">
        {!mapped && <Button icon={Trash2} variant="danger" onClick={remove}>{item.kind === 'folder' ? '删除目录' : '移除引用'}</Button>}
        {!mapped && item.source && <Button disabled={selectingSource} onClick={relocate}>重新定位</Button>}
        <Button variant="primary" type="submit" disabled={!name.trim() || !changed}>保存设置</Button>
      </div>
    </form>
  </Dialog>
}

const confirmationCopy = {
  space: {
    stop: ['停止发布', '访客将暂时无法访问这个空间。', '停止发布'],
    reset: ['重新生成链接', '旧链接会立即失效。请把新链接发给需要访问的人。', '重新生成'],
    delete: ['删除发布空间', '该空间及其发布引用会被移除，源文件保留。', '删除空间'],
  },
  receiver: {
    stop: ['停止收件', '访客将无法继续上传，正在传输的文件将取消。', '停止收件'],
    reset: ['重新生成收件链接', '旧收件链接和未完成的上传会立即失效。请把新链接发给需要上传的人。', '重新生成'],
    delete: ['删除收件空间', '收件链接和收件记录将移除，已接收的文件会保留。', '删除收件空间'],
  },
}

export function Confirmation({ target = 'space', action, busy, confirm, close }: {
  target?: AccessTarget; action: ConfirmationAction; busy: boolean; confirm: () => void; close: () => void
}) {
  const [title, description, button] = confirmationCopy[target][action]
  return <Dialog title={title} close={close}>
    <p className="dialog-copy">{description}</p>
    <div className="dialog-actions"><Button onClick={close}>取消</Button><Button variant={action === 'delete' ? 'danger' : 'primary'} disabled={busy} onClick={confirm}>{button}</Button></div>
  </Dialog>
}

