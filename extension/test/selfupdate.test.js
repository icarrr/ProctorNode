import { test } from 'node:test'
import assert from 'node:assert/strict'
import { decodeBundle, isAgentFolder, runUpdate, safePath, writeBundle } from '../src/selfupdate.js'

// Minimal in-memory FileSystemDirectoryHandle.
class FakeDir {
  constructor(log = []) {
    this.dirs = new Map()
    this.files = new Map()
    this.log = log
    this.prefix = ''
  }
  async getDirectoryHandle(name, opts = {}) {
    if (!this.dirs.has(name)) {
      if (!opts.create) throw Object.assign(new Error('not found'), { name: 'NotFoundError' })
      const d = new FakeDir(this.log)
      d.prefix = this.prefix + name + '/'
      this.dirs.set(name, d)
    }
    return this.dirs.get(name)
  }
  async getFileHandle(name, opts = {}) {
    if (!this.files.has(name) && !opts.create) throw Object.assign(new Error('not found'), { name: 'NotFoundError' })
    const path = this.prefix + name
    return {
      getFile: async () => ({ text: async () => new TextDecoder().decode(this.files.get(name)) }),
      createWritable: async () => {
        let data
        return {
          write: async (b) => (data = b),
          close: async () => {
            this.files.set(name, data)
            this.log.push(path)
          },
        }
      },
    }
  }
  read(path) {
    const parts = path.split('/')
    let d = this
    for (const p of parts.slice(0, -1)) d = d.dirs.get(p)
    return new TextDecoder().decode(d.files.get(parts[parts.length - 1]))
  }
}

const b64 = (s) => Buffer.from(s).toString('base64')
const enc = (s) => new TextEncoder().encode(s)

test('safePath rejects traversal and absolute paths', () => {
  for (const p of ['manifest.json', 'src/agent.js']) assert.equal(safePath(p), true, p)
  for (const p of ['', '/etc/x', '../x', 'src/../../x', 'a//b', 'a\\b', './x']) assert.equal(safePath(p), false, p)
})

test('decodeBundle checks the document', () => {
  assert.throws(() => decodeBundle({ files: {} }), /invalid update/)
  assert.throws(() => decodeBundle({ files: { 'manifest.json': b64('{}'), '../evil': b64('x') } }), /invalid file name/)
  const { version, files } = decodeBundle({ version: '0.5.1', files: { 'manifest.json': b64('{"v":1}') } })
  assert.equal(version, '0.5.1')
  assert.equal(new TextDecoder().decode(files['manifest.json']), '{"v":1}')
})

test('writeBundle creates folders and writes manifest.json last', async () => {
  const dir = new FakeDir()
  await writeBundle(dir, { 'manifest.json': enc('M'), 'src/agent.js': enc('A'), 'config.json': enc('C') })
  assert.deepEqual(dir.log, ['config.json', 'src/agent.js', 'manifest.json'])
  assert.equal(dir.read('src/agent.js'), 'A')
})

test('isAgentFolder accepts only the ProctorNode folder', async () => {
  const good = new FakeDir()
  await writeBundle(good, { 'manifest.json': enc('{"name":"ProctorNode Agent"}') })
  assert.equal(await isAgentFolder(good), true)
  const other = new FakeDir()
  await writeBundle(other, { 'manifest.json': enc('{"name":"Something else"}') })
  assert.equal(await isAgentFolder(other), false)
  assert.equal(await isAgentFolder(new FakeDir()), false) // Downloads root, no manifest
})

test('runUpdate fetches the bundle from the console and writes it', async () => {
  const dir = new FakeDir()
  const urls = []
  const fetch = async (url) => {
    urls.push(url)
    return {
      ok: true,
      json: async () => ({
        version: '0.5.1',
        files: { 'manifest.json': b64('{"name":"ProctorNode Agent","version":"0.5.1"}'), 'config.json': b64('{"server_url":"http://c:8080"}') },
      }),
    }
  }
  assert.equal(await runUpdate({ dir, server: 'http://c:8080', fetch }), '0.5.1')
  assert.deepEqual(urls, ['http://c:8080/install/chromebook.json'])
  assert.match(dir.read('manifest.json'), /0\.5\.1/)

  const refused = async () => ({ ok: false, status: 404 })
  await assert.rejects(runUpdate({ dir: new FakeDir(), server: 'http://c:8080', fetch: refused }), /refused.*404/)
})
