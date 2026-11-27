export class RequestError extends Error {
  constructor(public status: number, message: string) {
    super(message)
  }
}

export async function api<T>(url: string, method = 'GET', data?: unknown, signal?: AbortSignal): Promise<T> {
  const response = await fetch(url, {
    method, cache: 'no-store', signal,
    ...(data === undefined ? {} : { headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data) }),
  })
  return readResponse<T>(response)
}

export function chooseLocalDirectory(): Promise<string[]> {
  return api('/api/local/filesystem/choose-directory', 'POST')
}

export function visitorLink(link?: string, address?: string): string | undefined {
  if (!link || !address) return undefined
  const { pathname, search, hash } = new URL(link)
  return address + pathname + search + hash
}

export const maxUploadFileGiB = 20
export const maxUploadFileBytes = maxUploadFileGiB * 1024 ** 3

export async function importDroppedFile(base: string, parent: string, file: File): Promise<Entry> {
  if (file.size > maxUploadFileBytes) throw new RequestError(413, `单个拖入文件不能超过 ${maxUploadFileGiB} GiB。`)
  const params = new URLSearchParams({ parent, name: file.name })
  const response = await fetch(base + '/nodes/import?' + params, {
    method: 'POST', body: file, headers: { 'Content-Type': 'application/octet-stream' },
  })
  return readResponse<Entry>(response)
}

async function readResponse<T>(response: Response): Promise<T> {
  if (!response.ok) {
    const error = await response.json().catch(() => null) as { message?: string } | null
    throw new RequestError(response.status, error?.message || (response.status === 401
      ? '工作台会话已失效，请再次打开云桥lite。'
      : '当前操作未能完成，请重试。'))
  }
  return response.status === 204 ? undefined as T : await response.json() as T
}

export function errorText(error: unknown): string {
  return error instanceof RequestError ? error.message : '暂时无法连接到服务，请重试。'
}

export const Visible = 1
export const Preview = 2
export const Download = 4

export interface Entry {
  id: string
  parent: string
  name: string
  kind: 'folder' | 'file' | 'mount' | 'mapped-folder'
  source?: string
  dropped?: boolean
  unavailable?: boolean
  permissions: number
  size: number
  modified?: number
  format?: string
  childCount?: number
}

export interface Listing { items: Entry[]; trail: Entry[]; totalFiles: number; cover?: Entry }

export function listPath(path: string, parent: string, query: string): string {
  return path + '?' + new URLSearchParams({ parent, q: query })
}

export function fileSize(size: number): string {
  if (size < 1024) return size + ' B'
  if (size < 1024 ** 2) return (size / 1024).toFixed(1) + ' KB'
  if (size < 1024 ** 3) return (size / 1024 ** 2).toFixed(1) + ' MB'
  return (size / 1024 ** 3).toFixed(1) + ' GB'
}

export function dateLabel(value?: number, time = false): string {
  if (!value) return '—'
  return new Intl.DateTimeFormat('zh-CN', { month: '2-digit', day: '2-digit', ...(time ? { hour: '2-digit', minute: '2-digit' } : {}) }).format(value)
}
