const ENDPOINT = 'https://opencode.ai/inference/openai/v1/chat/completions'
const B62 = '0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz'
const MOD = 2 ** 36

function randomSuffix(n: number): string {
  let out = ''
  for (let i = 0; i < n; i++) out += B62[Math.floor(Math.random() * B62.length)]
  return out
}

const body = await Bun.file('/probe_body.json').text()
const stamp = Date.now() % MOD
const session = 'ses_' + (MOD - 1 - stamp).toString(16).padStart(9, '0') + 'ffe' + randomSuffix(14)
const request = 'msg_' + stamp.toString(16).padStart(9, '0') + '001' + randomSuffix(14)

const headers: Record<string, string> = {
  Authorization: 'Bearer public',
  'Content-Type': 'application/json',
  'User-Agent': 'opencode/1.19.5 ai-sdk/provider-utils/4.0.23 runtime/bun/1.4.4',
  'x-opencode-client': 'cli',
  'x-opencode-project': 'global',
  'x-opencode-request': request,
  'x-opencode-session': session,
  'x-opencode-session-id': session,
  Accept: '*/*',
}

try {
  const res = await fetch(ENDPOINT, {
    method: 'POST',
    headers,
    body,
    signal: AbortSignal.timeout(25000),
  })
  console.log('STATUS:' + res.status)
  console.log('LOG:' + (res.headers.get('x-opencode-log-id') || ''))
  console.log('MODEL:' + (res.headers.get('x-zen-model') || ''))
  console.log('RETRY:' + (res.headers.get('retry-after') || ''))
  const reader = res.body?.getReader()
  let first = ''
  if (reader) {
    const { value } = await reader.read()
    if (value) first = new TextDecoder().decode(value).slice(0, 512)
    await reader.cancel().catch(() => {})
  }
  console.log('BODY:' + first.replace(/\n/g, ' '))
} catch (err) {
  const name = err instanceof Error ? err.name : ''
  const message = err instanceof Error ? err.message : String(err)
  console.log('ERR:' + name + ' ' + message)
}
