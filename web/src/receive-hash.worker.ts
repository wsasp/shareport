import { sha256 } from '@noble/hashes/sha2.js'

self.onmessage = async (event: MessageEvent<File>) => {
  try {
    const hash = sha256.create()
    const file = event.data
    const chunk = 4 * 1024 * 1024
    for (let start = 0; start < file.size; start += chunk) {
      hash.update(new Uint8Array(await file.slice(start, start + chunk).arrayBuffer()))
    }
    const digest = Array.from(hash.digest(), byte => byte.toString(16).padStart(2, '0')).join('')
    self.postMessage({ digest })
  } catch {
    self.postMessage({ error: '无法读取文件，请重新选择。' })
  }
}
