// Copied from web/verify/src/tar.ts by sdk/typescript/scripts/sync-verify.mjs (S31). Don't edit this copy:
// edit web/verify/src/tar.ts, then run npm run sync-verify. make sdk-sync-verify fails on drift.
// Zero-dependency streaming gzip + POSIX USTAR/PAX tar reader for Deedglass bundles.

import { UnsupportedError, VerifyError } from './errors.js';

export const DEFAULT_MAX_DECOMPRESSED_BYTES: number = 64 * 1024 * 1024;
export const DEFAULT_MAX_ENTRIES: number = 64;
export const DEFAULT_MAX_ENTRY_BYTES: number = 32 * 1024 * 1024;

export interface TarEntry {
  name: string;
  data: Uint8Array;
}

export interface UntarOptions {
  maxDecompressedBytes?: number | undefined;
  maxEntries?: number | undefined;
  maxEntryBytes?: number | undefined;
}

const td = new TextDecoder('utf-8', { fatal: true });
const bad = () => new VerifyError('bundle_invalid', { detail: 'invalid bundle' });
const field = (b: Uint8Array) => {
  const z = b.indexOf(0);
  return String.fromCharCode(...b.subarray(0, z < 0 ? b.length : z));
};
const octal = (b: Uint8Array) => {
  if (b.length && (b[0]! & 0x80)) return null;
  const s = field(b).trim();
  return s === '' ? 0 : /^[0-7]+$/.test(s) ? parseInt(s, 8) : null;
};

function parsePax(bytes: Uint8Array): Record<string, string> {
  const t = td.decode(bytes);
  const out: Record<string, string> = {};
  for (let p = 0; p < t.length; ) {
    const sp = t.indexOf(' ', p), nl = t.indexOf('\n', p);
    const len = sp > p && nl >= sp ? parseInt(t.slice(p, sp), 10) : 0;
    if (!(len > 0) || p + len > t.length) throw bad();
    const eq = t.indexOf('=', sp + 1);
    if (eq < 0 || eq >= p + len - 1) throw bad();
    out[t.slice(sp + 1, eq)] = t.slice(eq + 1, p + len - 1);
    p += len;
  }
  return out;
}

function parseTar(raw: Uint8Array, maxEntries: number, maxEntryBytes: number): TarEntry[] {
  if (raw.length < 1024 || raw.length % 512 !== 0) throw bad();
  const entries: TarEntry[] = [];
  const seen = new Set<string>();
  let paxG: Record<string, string> = {}, paxN: Record<string, string> = {}, gnuName: string | null = null;

  for (let off = 0; off + 512 <= raw.length; ) {
    const h = raw.subarray(off, off + 512);
    if (h.every((b) => b === 0)) {
      for (off += 512; off + 512 <= raw.length; off += 512) if (!raw.subarray(off, off + 512).every((b) => b === 0)) throw bad();
      if (gnuName !== null || Object.keys(paxN).length) throw bad();
      return entries;
    }
    const want = octal(h.subarray(148, 156));
    let sum = 0;
    for (let i = 0; i < 512; i++) sum += i >= 148 && i < 156 ? 32 : h[i]!;
    const size = octal(h.subarray(124, 136));
    if (want === null || sum !== want || size === null) throw bad();

    const tf = h[156] === 0 ? '0' : String.fromCharCode(h[156]!);
    off += 512;
    const pad = Math.ceil(size / 512) * 512;
    if (off + pad > raw.length) throw bad();
    const data = raw.subarray(off, off + size);
    off += pad;

    if (tf === 'x' || tf === 'g') {
      if (size > 65536) throw bad();
      const p = parsePax(data);
      if (tf === 'g') paxG = { ...paxG, ...p };
      else paxN = { ...paxN, ...p };
      continue;
    }
    if (tf === 'L') {
      if (size > 65536) throw bad();
      gnuName = td.decode(data).replace(/\0+$/, '');
      continue;
    }
    if (tf !== '0') throw bad();

    const base = field(h.subarray(0, 100)), prefix = field(h.subarray(345, 500));
    const name = paxN['path'] ?? gnuName ?? paxG['path'] ?? (prefix ? `${prefix}/${base}` : base);
    const link = paxN['linkpath'] ?? field(h.subarray(157, 257));
    const pSize = paxN['size'] ?? paxG['size'];
    paxN = {}; gnuName = null;

    if (!name || /[/\\]|\.\.|\0/.test(name) || name[0] === '.' || link !== '') throw bad();
    if (pSize !== undefined && Number(pSize) !== size) throw bad();
    if (size > maxEntryBytes || seen.has(name) || entries.length >= maxEntries) throw bad();
    seen.add(name);
    entries.push({ name, data: data.slice() });
  }
  throw bad();
}

/** Decompresses a gzip stream up to maxDecompressedBytes before tar parsing. */
export async function untarGzip(input: Uint8Array | ReadableStream<Uint8Array>, opts: UntarOptions = {}): Promise<TarEntry[]> {
  if (typeof DecompressionStream === 'undefined') throw new UnsupportedError('No gzip stream.');
  const maxBytes = opts.maxDecompressedBytes ?? DEFAULT_MAX_DECOMPRESSED_BYTES;
  const src = input instanceof Uint8Array
    ? (() => { let o = 0; return new ReadableStream<Uint8Array>({ pull(c) { o >= input.length ? c.close() : c.enqueue(input.subarray(o, (o = Math.min(input.length, o + 16384)))); } }); })()
    : input;
  const reader = src.pipeThrough(new DecompressionStream('gzip') as unknown as ReadableWritablePair<Uint8Array, Uint8Array>).getReader();
  const chunks: Uint8Array[] = [];
  let total = 0;
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) break;
      if ((total += value.byteLength) > maxBytes) {
        await reader.cancel('decompressed_limit').catch(() => {});
        throw bad();
      }
      chunks.push(value);
    }
  } catch (e) {
    await reader.cancel().catch(() => {});
    throw e instanceof VerifyError ? e : bad();
  }
  const raw = new Uint8Array(total);
  for (let i = 0, p = 0; i < chunks.length; p += chunks[i]!.byteLength, i++) raw.set(chunks[i]!, p);
  return parseTar(raw, opts.maxEntries ?? DEFAULT_MAX_ENTRIES, opts.maxEntryBytes ?? DEFAULT_MAX_ENTRY_BYTES);
}
