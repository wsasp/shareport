import { Upload } from 'tus-js-client'
import { RequestError } from './api'

export const chunk = 4 * 1024 * 1024
export const maxFiles = 20

export interface RemoteUpload {
  id: string
  request: string
  name: string
  size: number
  sha256: string
  offset: number
  state: string
  savedName?: string
  message?: string
}

export function randomHex(bytes: number) {
  return Array.from(crypto.getRandomValues(new Uint8Array(bytes)), byte => byte.toString(16).padStart(2, '0')).join('')
}

export async function browserOwner(token: string): Promise<string> {
  const database = await new Promise<IDBDatabase>((resolve, reject) => {
    const request = indexedDB.open('shareport-receive', 1)
    request.onupgradeneeded = () => request.result.createObjectStore('visitors')
    request.onsuccess = () => resolve(request.result)
    request.onerror = () => reject(request.error)
  })
  try {
    return await new Promise<string>((resolve, reject) => {
      const tx = database.transaction('visitors', 'readwrite')
      const store = tx.objectStore('visitors')
      const get = store.get(token)
      let owner = ''
      get.onsuccess = () => {
        owner = typeof get.result === 'string' ? get.result : randomHex(32)
        if (!get.result) store.put(owner, token)
      }
      tx.oncomplete = () => resolve(owner)
      tx.onerror = () => reject(tx.error)
      tx.onabort = () => reject(tx.error)
    })
  } finally { database.close() }
}

export function digestFile(file: File, signal: AbortSignal): Promise<string> {
  return new Promise((resolve, reject) => {
    signal.throwIfAborted()
    const worker = new Worker(new URL('./receive-hash.worker.ts', import.meta.url), { type: 'module' })
    function close() { worker.terminate(); signal.removeEventListener('abort', abort) }
    function abort() { close(); reject(signal.reason) }
    signal.addEventListener('abort', abort, { once: true })
    worker.onmessage = (event: MessageEvent<{ digest?: string; error?: string }>) => {
      close()
      if (event.data.digest) resolve(event.data.digest)
      else reject(new Error(event.data.error || '无法校验文件。'))
    }
    worker.onerror = () => { close(); reject(new Error('无法启动文件校验。')) }
    worker.postMessage(file)
  })
}

export function receiveTransport(token: string, owner: string) {
  const base = '/api/receive/' + token
  const endpoint = '/tus/' + token + '/uploads'
  const headers = { 'X-Receive-Key': owner }
  async function request<T>(path: string, method: string, signal?: AbortSignal, extra?: HeadersInit): Promise<T> {
    const custom = new Headers(extra)
    custom.set('X-Receive-Key', owner)
    const response = await fetch(path, { method, headers: custom, cache: 'no-store', signal })
    if (!response.ok) {
      const error = await response.json().catch(() => null) as { message?: string } | null
      throw new RequestError(response.status, error?.message || '上传服务暂时不可用。')
    }
    return response.status === 204 ? undefined as T : await response.json() as T
  }

  async function runTus(file: File, task: { id?: string; request: string; name: string; sha256: string },
    signal: AbortSignal, setID: (id: string) => void, progress: (offset: number) => void) {
    let priorURL: string | undefined
    if (task.id) {
      const response = await fetch(endpoint + '/' + task.id, { method: 'HEAD', headers: { ...headers, 'Tus-Resumable': '1.0.0' }, signal, cache: 'no-store' })
      if (response.ok) {
        const offset = Number(response.headers.get('Upload-Offset') || '0')
        progress(offset)
        if (offset === file.size) return task.id
        priorURL = endpoint + '/' + task.id
      } else if (response.status !== 409) {
        throw new RequestError(response.status, '无法继续此上传，请重新验证或选择文件。')
      }
    }
    return await new Promise<string>((resolve, reject) => {
      signal.throwIfAborted()
      function done() { signal.removeEventListener('abort', abort) }
      function abort() { void upload.abort().catch(() => {}); done(); reject(signal.reason) }
      function currentID() {
        const value = upload.url ?? priorURL
        if (!value) return ''
        const url = new URL(value, location.href)
        if (url.origin !== location.origin || !url.pathname.startsWith(endpoint + '/')) throw new Error('上传地址无效。')
        return url.pathname.split('/').at(-1) || ''
      }
      const upload = new Upload(file, {
        endpoint, uploadUrl: priorURL, chunkSize: chunk, retryDelays: [0, 1000, 2500, 5000],
        storeFingerprintForResuming: false, metadata: { filename: task.name, sha256: task.sha256 },
        headers: { ...headers, 'X-Upload-Request-ID': task.request },
        onAfterResponse: (_req, response) => {
          const locationHeader = response.getHeader('Location')
          if (locationHeader) {
            const url = new URL(locationHeader, location.href)
            if (url.origin === location.origin && url.pathname.startsWith(endpoint + '/')) setID(url.pathname.split('/').at(-1) || '')
          }
        },
        onChunkComplete: (_size, confirmed) => progress(confirmed),
        onError: error => {
          done()
          const response = 'originalResponse' in error ? (error as { originalResponse?: { getStatus(): number; getBody(): string } }).originalResponse : undefined
          const status = response?.getStatus()
          if (status) {
            let message = '上传中断，可从已确认的位置继续。'
            try { message = (JSON.parse(response?.getBody() || '') as { message?: string }).message || message } catch { /* protocol error */ }
            reject(new RequestError(status, message))
          } else reject(new Error('连接已中断，可从已确认的位置继续。'))
        },
        onSuccess: () => {
          done()
          try {
            const id = currentID()
            if (!id) throw new Error('服务端没有返回上传任务。')
            setID(id)
            resolve(id)
          } catch (error) { reject(error) }
        },
      })
      signal.addEventListener('abort', abort, { once: true })
      upload.start()
    })
  }

  return {
    list: (signal: AbortSignal) => request<RemoteUpload[]>(base + '/uploads', 'GET', signal),
    status: (id: string, signal: AbortSignal) => request<RemoteUpload>(base + '/uploads/' + id, 'GET', signal),
    commit: (id: string, signal: AbortSignal) => request<RemoteUpload>(base + '/uploads/' + id + '/commit', 'POST', signal),
    cancel: (requestID: string) => request<void>(base + '/requests/' + requestID, 'DELETE'),
    upload: runTus,
  }
}

export function delay(ms: number, signal: AbortSignal) {
  return new Promise<void>((resolve, reject) => {
    signal.throwIfAborted()
    const timer = window.setTimeout(() => { signal.removeEventListener('abort', abort); resolve() }, ms)
    function abort() { window.clearTimeout(timer); reject(signal.reason) }
    signal.addEventListener('abort', abort, { once: true })
  })
}
