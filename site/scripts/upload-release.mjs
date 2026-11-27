// Uploads dist/bundles/* to Vercel Blob and publishes releases/latest.json,
// which the website reads (through the /latest.json rewrite in vercel.json).
//
//   BLOB_READ_WRITE_TOKEN=… node site/scripts/upload-release.mjs <version> [bundles-dir]
//
// Layout in the store:
//   releases/<version>/<bundle>      immutable, cached by the CDN for a long time
//   releases/latest.json             overwritten each release, short cache
// Only the newest KEEP versions are kept, so the store stays within the free quota.
import { createHash } from "node:crypto";
import { readFile, readdir, stat } from "node:fs/promises";
import { join } from "node:path";
import { del, list, put } from "@vercel/blob";

const KEEP = 3;
const version = process.argv[2];
const dir = process.argv[3] ?? "dist/bundles";
if (!version) throw new Error("usage: upload-release.mjs <version> [bundles-dir]");
if (!process.env.BLOB_READ_WRITE_TOKEN) throw new Error("BLOB_READ_WRITE_TOKEN is not set");
if (!/^[\w.+-]+$/.test(version)) throw new Error(`bad version: ${version}`);

// proctornode-<version>-<os>-<arch>.<ext>
const NAME = /^proctornode-.+-(windows|linux|darwin)-(amd64|arm64)\.(zip|tar\.xz)$/;

const files = [];
for (const name of (await readdir(dir)).sort()) {
  const m = NAME.exec(name);
  if (!m && name !== "SHA256SUMS") continue;
  const path = join(dir, name);
  const body = await readFile(path);
  const sha256 = createHash("sha256").update(body).digest("hex");
  const blob = await put(`releases/${version}/${name}`, body, {
    access: "public",
    addRandomSuffix: false,
    allowOverwrite: true, // re-running a failed release job must not fail here
    multipart: body.length > 5 * 1024 * 1024,
    contentType: name.endsWith(".zip") ? "application/zip" : name.endsWith(".xz") ? "application/x-xz" : "text/plain",
  });
  console.log(`uploaded ${name} (${(body.length / 1048576).toFixed(1)} MB)`);
  if (m) files.push({ os: m[1], arch: m[2], name, size: (await stat(path)).size, sha256, url: blob.downloadUrl });
  else files.push({ name, url: blob.url, checksums: true });
}
if (!files.some((f) => f.os)) throw new Error(`no bundles found in ${dir}; run make bundles first`);

const manifest = { version, date: new Date().toISOString(), files };
await put("releases/latest.json", JSON.stringify(manifest, null, 2), {
  access: "public",
  addRandomSuffix: false,
  allowOverwrite: true,
  cacheControlMaxAge: 60,
  contentType: "application/json",
});
console.log(`published releases/latest.json → ${version}`);

// Prune: group blobs by version folder, keep the KEEP most recently uploaded.
const byVersion = new Map();
let cursor;
do {
  const page = await list({ prefix: "releases/", cursor });
  for (const b of page.blobs) {
    const v = b.pathname.split("/")[1];
    if (!v || b.pathname === "releases/latest.json") continue;
    const e = byVersion.get(v) ?? { urls: [], at: 0 };
    e.urls.push(b.url);
    e.at = Math.max(e.at, new Date(b.uploadedAt).getTime());
    byVersion.set(v, e);
  }
  cursor = page.hasMore ? page.cursor : undefined;
} while (cursor);
const old = [...byVersion.entries()].filter(([v]) => v !== version).sort((a, b) => b[1].at - a[1].at).slice(KEEP - 1);
for (const [v, e] of old) {
  await del(e.urls);
  console.log(`pruned ${v}`);
}
