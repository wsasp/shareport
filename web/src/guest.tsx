import { useEffect, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { Files, Folder, LockKeyhole, Radio, WifiOff } from 'lucide-react'
import '@fontsource-variable/manrope/wght.css'
import '@fontsource/ibm-plex-mono/400.css'
import { api, Download, errorText, listPath, Preview, RequestError, type Entry, type Listing } from './api'
import { Breadcrumb, Button, Empty, Feedback, FilePreview, FileTable, Topbar, VisualSignal } from './ui'
import './styles.css'
import { ReceiveGuest } from './receive-guest'

interface Space { name: string; description: string }
const token = location.pathname.split('/')[2] || ''
const root = '/api/share/' + encodeURIComponent(token)

function Guest() {
  const [space, setSpace] = useState<Space | null>(null)
  const [password, setPassword] = useState('')
  const [locked, setLocked] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [listError, setListError] = useState('')
  const [parent, setParent] = useState('')
  const [list, setList] = useState<Listing | null>(null)
  const [preview, setPreview] = useState<Entry | null>(null)
  const [failedCoverURL, setFailedCoverURL] = useState('')
  const candidate = list?.cover
  const coverURL = candidate ? fileURL(candidate) + '/preview/1?v=' + (candidate.modified ?? 0) : ''
  const cover = coverURL === failedCoverURL ? undefined : candidate
  const [revision, setRevision] = useState(0)

  function onExpired(error: unknown) {
    if (!(error instanceof RequestError) || (error.status !== 401 && error.status !== 410)) return false
    setSpace(null)
    setLocked(error.status === 401)
    setError(error.status === 401 ? '' : error.message)
    setPreview(null)
    setList(null)
    return true
  }

  useEffect(() => {
    const controller = new AbortController()
    void api<Space>(root, 'GET', undefined, controller.signal).then(data => {
      setSpace(data)
      setLocked(false)
      setError('')
    }).catch(error => {
      if (controller.signal.aborted) return
      setSpace(null)
      setLocked(error instanceof RequestError && error.status === 401)
      setError(error instanceof RequestError && error.status === 401 ? '' : errorText(error))
    })
    return () => controller.abort()
  }, [revision])

  useEffect(() => {
    if (!space) return
    const controller = new AbortController()
    let timer: number
    async function refresh() {
      try {
        const result = await api<Listing>(listPath(root + '/nodes', parent, ''), 'GET', undefined, controller.signal)
        setList(result)
        setListError('')
      } catch (error) {
        if (controller.signal.aborted || onExpired(error)) return
        if (error instanceof RequestError && error.status === 404) {
          if (parent) { setParent(''); setList(null); return }
          setRevision(value => value + 1)
          return
        }
        setListError(errorText(error))
      }
      if (!controller.signal.aborted) timer = window.setTimeout(() => void refresh(), 3000)
    }
    void refresh()
    return () => { controller.abort(); window.clearTimeout(timer) }
  }, [space, parent, revision])

  useEffect(() => {
    if (!list || !preview) return
    const latest = list.items.find(item => item.id === preview.id) || (preview.id === cover?.id ? cover : undefined)
    if (!latest || !(latest.permissions & Preview)) setPreview(null)
    else if (latest.permissions !== preview.permissions || latest.modified !== preview.modified) setPreview(latest)
  }, [list, preview, cover])

  async function verify() {
    setBusy(true)
    setError('')
    try {
      await api(root + '/session', 'POST', { password })
      setPassword('')
      setRevision(value => value + 1)
    } catch (error) { setError(errorText(error)) }
    finally { setBusy(false) }
  }

  function navigate(id: string) {
    if (id !== parent) setList(null)
    setParent(id)
  }

  return <>
    <Topbar visitor online={!!space || locked} />
    <main className="guest frame">
      {!space ? <>
        <div className="visitor-intro visitor-intro--blocked">
          <VisualSignal />
          <div className="visitor-intro-body"><span className="broadcast-label"><Radio size={17} />发布空间</span>
            <h1>{locked ? '访问受保护的空间' : error ? error.replace(/。$/, '') : '正在打开分享…'}</h1>
          </div>
        </div>
        {locked ? <section className="gate">
          <span className="gate-icon"><LockKeyhole size={25} /></span><h2>输入访问密码</h2><p>这个空间受密码保护。</p>
          <form className="form-stack" onSubmit={event => { event.preventDefault(); void verify() }}>
            <label>访问密码<input type="password" autoComplete="current-password" required maxLength={256} value={password}
              onChange={event => { setPassword(event.target.value); setError('') }} /></label>
            <Feedback message={error} warning /><Button variant="primary" disabled={busy} type="submit">进入空间</Button>
          </form>
        </section> : error && <Empty icon={WifiOff} title="无法打开链接" detail="请联系发布者检查网络状态或获取新链接。"
          action={<Button onClick={() => setRevision(value => value + 1)}>重新打开</Button>} />}
      </> : <>
        <section className={'visitor-intro' + (cover ? ' visitor-intro--cover' : '')}>
          {cover ? <button type="button" className="visitor-cover" aria-label={'预览封面 ' + cover.name} onClick={() => setPreview(cover)}>
            <img src={coverURL} alt={cover.name} onError={() => setFailedCoverURL(coverURL)} />
          </button> : <VisualSignal />}
          <div className="visitor-intro-body"><span className="broadcast-label"><Radio size={17} />发布空间</span>
            <h1>{space.name}<span aria-hidden="true">.</span></h1>{space.description && <p>{space.description}</p>}
          </div>
        </section>
        <div className="visitor-grid">
          <section className="guest-files">
            <div className="guest-files-title"><div><Files size={21} /><h2>分享文件</h2></div><span className="counter">{list?.totalFiles ?? 0} 个文件</span></div>
            <Breadcrumb trail={list?.trail || []} select={navigate} />
            <Feedback message={listError} warning />
            {list?.items.length ? <FileTable rows={list.items} openFolder={item => navigate(item.id)} preview={setPreview} download={item => fileURL(item) + '/download'} visitor />
              : !listError && <Empty icon={Folder} title={!list ? '正在读取目录…' : parent ? '这个目录是空的' : '这里暂时没有分享文件'} />}
          </section>
        </div>
      </>}
      <footer className="page-footer"><span><Radio size={14} />仅在局域网分享</span><span>云桥lite · 访客体验</span></footer>
    </main>
    {preview && <FilePreview key={preview.id} item={preview} url={fileURL(preview) + '/preview'} close={() => setPreview(null)}
      download={preview.permissions & Download ? fileURL(preview) + '/download' : undefined} expired={onExpired} />}
  </>
}

function fileURL(item: Entry): string {
  return root + '/nodes/' + encodeURIComponent(item.id)
}

const receiving = location.pathname.startsWith('/r/')
if (receiving) document.title = '云桥lite · 收件空间'
createRoot(document.getElementById('root')!).render(receiving ? <ReceiveGuest token={encodeURIComponent(token)} /> : <Guest />)
