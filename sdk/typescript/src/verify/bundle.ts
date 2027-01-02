// Copied from web/verify/src/bundle.ts by sdk/typescript/scripts/sync-verify.mjs (S31). Don't edit this copy:
// edit web/verify/src/bundle.ts, then run npm run sync-verify. make sdk-sync-verify fails on drift.
// Browser and Node bundle verifier matching internal/deed/bundleseal.go and archive/.

import { ALG_ED25519, ALG_MLDSA65, acceptedAlone, sealShapeOK } from './alg.js';
import { decodeB64url } from './b64url.js';
import { UnsupportedError, VerifyError } from './errors.js';
import { canonicalize } from './jcs.js';
import { SealKeySet, parseKeySet } from './keys.js';
import { mldsa65Verify } from './mldsa.js';
import { type BundleStatus, type Report, Verifier, type VerifyOptions, failureFrom, splitLines, warningMessage } from './report.js';
import { Decoder, asObj, closed, isID, parseTime, reDigest } from './schema.js';
import { sha256Hex, subtle } from './sha256.js';
import { type JsonValue, parseStrictValue } from './strict.js';
import { untarGzip } from './tar.js';

export type { BundleStatus };

const MAX_SEAL = 16384;
const limitOf = (n: string) =>
  n === 'deeds.jsonl' ? 33554432 : n === 'keys.json' || n === 'timestamps.json' ? 1048576 : n === 'manifest.seal.json' ? MAX_SEAL : 65536;
const utf8 = new TextEncoder();

export interface BundleVerifyOptions {
  keys?: SealKeySet | null | undefined;
  strict?: boolean | undefined;
  all?: boolean | undefined;
  keysPinned?: boolean | undefined;
  keySource?: string | undefined;
  input?: string | undefined;
  maxDecompressedBytes?: number | undefined;
  onProgress?: ((n: number) => void) | undefined;
}

const bad = (d = 'invalid bundle') => new VerifyError('bundle_invalid', { detail: d });
const sErr = (key: string, detail: string) => new VerifyError('bundle_seal_invalid', { key, detail });

function parseCanon(bytes: Uint8Array, name: string): JsonValue {
  let v: JsonValue;
  try { v = parseStrictValue(bytes, true); } catch { throw bad(); }
  const c = utf8.encode(canonicalize(v));
  if (c.length !== bytes.length || c.some((b, i) => b !== bytes[i])) throw bad(`non-canonical ${name}`);
  return v;
}

function checkManifest(raw: Uint8Array, hasTs: boolean) {
  const o = asObj(parseCanon(raw, 'manifest.json'), ''), d = new Decoder();
  closed(o, ['object', 'v', 'org', 'issuer', 'created_at', 'generator', 'range', 'chain', 'kinds', 'files']);
  const obj = d.s(o, 'object'), v = d.i(o, 'v'), org = d.s(o, 'org');
  d.s(o, 'issuer');
  const createdMs = parseTime(d.s(o, 'created_at'));
  const g = d.obj(o, 'generator', ['name', 'version', 'commit']);
  if (g) for (const k of ['name', 'version', 'commit']) d.s(g, k);
  const r = d.obj(o, 'range', ['first_seq', 'last_seq', 'count', 'from', 'to']);
  const rng = r ? [d.i(r, 'first_seq'), d.i(r, 'last_seq'), d.i(r, 'count'), d.s(r, 'from'), d.s(r, 'to')] as const : [0, 0, 0, '', ''] as const;
  const ch = d.obj(o, 'chain', ['anchor', 'head']);
  const anc = ch ? d.obj(ch, 'anchor', ['kind', 'seq', 'body_hash']) : null;
  const hd = ch ? d.obj(ch, 'head', ['seq', 'deed_id', 'body_hash']) : null;
  const anchor = anc ? [d.s(anc, 'kind'), d.i(anc, 'seq'), d.s(anc, 'body_hash')] as const : ['', 0, ''] as const;
  const head = hd ? [d.i(hd, 'seq'), d.s(hd, 'deed_id'), d.s(hd, 'body_hash')] as const : [0, '', ''] as const;
  const ko = d.obj(o, 'kinds', ['action', 'admin', 'amendment']);
  const kinds: Record<string, number> = {};
  if (ko) for (const k of ['action', 'admin', 'amendment']) kinds[k] = d.i(ko, k);
  const fKeys = ['README.txt', 'keys.json', 'deeds.jsonl'];
  if (hasTs) fKeys.push('timestamps.json');
  const fo = d.obj(o, 'files', fKeys);
  const files: Record<string, { bytes: number; sha256: string; lines?: number }> = {};
  if (fo) for (const k of fKeys) {
    const fe = d.obj(fo, k, k === 'deeds.jsonl' ? ['bytes', 'sha256', 'lines'] : ['bytes', 'sha256']);
    if (fe) files[k] = k === 'deeds.jsonl' ? { bytes: d.i(fe, 'bytes'), sha256: d.s(fe, 'sha256'), lines: d.i(fe, 'lines') } : { bytes: d.i(fe, 'bytes'), sha256: d.s(fe, 'sha256') };
  }
  if (d.err || obj !== 'deed_bundle_manifest' || v !== 1 || createdMs === null || rng[2] < 1 || rng[0] < 1 || rng[1] - rng[0] + 1 !== rng[2] || head[0] !== rng[1] || fKeys.some((k) => !/^[0-9a-f]{64}$/.test(files[k]!.sha256))) {
    throw bad();
  }
  return { org, createdMs, rng, anchor, head, kinds, files };
}

function parseSeal(raw: Uint8Array) {
  const o = asObj(parseCanon(raw, 'manifest.seal.json'), ''), d = new Decoder();
  const v2 = Object.prototype.hasOwnProperty.call(o.m, 'v');
  closed(o, v2 ? ['object', 'v', 'manifest_hash', 'seals'] : ['object', 'manifest_hash', 'seal', 'seal_key_id']);
  const obj = d.s(o, 'object'), ver = v2 ? d.i(o, 'v') : 1, mh = d.s(o, 'manifest_hash');
  const seals: { alg: string; seal: string; seal_key_id: string }[] = [];
  if (!v2) seals.push({ alg: ALG_ED25519, seal: d.s(o, 'seal'), seal_key_id: d.s(o, 'seal_key_id') });
  else if (Array.isArray(o.m['seals']) && o.m['seals'].length > 0 && o.m['seals'].length <= 4) {
    for (let i = 0; i < o.m['seals'].length; i++) {
      const se = asObj(o.m['seals'][i], `seals[${i}]`);
      closed(se, ['alg', 'seal', 'seal_key_id']);
      seals.push({ alg: d.s(se, 'alg'), seal: d.s(se, 'seal'), seal_key_id: d.s(se, 'seal_key_id') });
    }
  } else throw bad();
  d.check();
  const sA = new Set<string>(), sK = new Set<string>();
  if (obj !== 'deed_bundle_seal' || (v2 && ver !== 2) || !reDigest.test(mh) || seals.some((s) => !isID('sk', s.seal_key_id) || !sealShapeOK(s.alg, s.seal) || sA.has(s.alg) || !sA.add(s.alg) || sK.has(s.seal_key_id) || !sK.add(s.seal_key_id))) {
    throw bad();
  }
  return { v: v2 ? 2 : 1, mh, seals };
}

async function verifySeal(bs: ReturnType<typeof parseSeal>, mfBytes: Uint8Array, ks: SealKeySet, createdMs: number): Promise<void> {
  const primary = bs.seals[0]!.seal_key_id;
  if ('sha256:' + (await sha256Hex(mfBytes)) !== bs.mh) throw sErr(primary, 'hash mismatch');
  const active = ks.activeAlgs(createdMs);
  if (bs.v === 1 && (!acceptedAlone(ALG_ED25519, createdMs) || active.includes(ALG_MLDSA65))) throw sErr(primary, 'pq required');
  const seen = new Set<string>();
  for (const sv of bs.seals) {
    const e = ks.lookup(sv.seal_key_id);
    if (!e || e.key.alg !== sv.alg || ks.validAt(sv.seal_key_id, createdMs) !== '') throw sErr(sv.seal_key_id, 'bad key');
    const msg = utf8.encode((bs.v === 1 ? 'deedglass/bundle/v1\n' : `deedglass/bundle/v2/${sv.alg.toLowerCase()}\n`) + bs.mh);
    const sig = decodeB64url(sv.seal.slice(sv.alg.toLowerCase().length + 1));
    let ok = false;
    if (sv.alg === ALG_ED25519 && sig) ok = await subtle().verify({ name: 'Ed25519' }, await ks.cryptoKey(sv.seal_key_id), sig as BufferSource, msg);
    else if (sv.alg === ALG_MLDSA65 && sig) {
      const pk = ks.mldsaKey(sv.seal_key_id);
      ok = pk !== null && mldsa65Verify(pk, msg, sig);
    }
    if (!ok) throw sErr(sv.seal_key_id, 'bad seal');
    seen.add(sv.alg);
  }
  if (bs.v === 2 && (!seen.has(ALG_MLDSA65) || active.some((a) => !seen.has(a)))) throw sErr(primary, 'missing alg');
}

function failReport(keys: SealKeySet | null, keysPinned: boolean, status: BundleStatus, ve: VerifyError, input: string): Promise<Report> {
  const v = new Verifier(keys, { keysPinned });
  v.setBundle(status);
  v.fail({ ...failureFrom(ve), input });
  return v.report();
}

/** Verifies a compressed .tar.gz Deedglass export bundle offline with zero external network calls. */
export async function verifyBundle(inputBytes: Uint8Array | ReadableStream<Uint8Array>, opts: BundleVerifyOptions = {}): Promise<Report> {
  const input = opts.input ?? 'bundle.tar.gz';
  const status: BundleStatus = { manifest: 'mismatch', manifest_seal: 'missing', sealed_by: null, files: 0, input };
  const keysPinned = opts.keysPinned ?? Boolean(opts.keys);
  let entries;
  try {
    entries = await untarGzip(inputBytes, { maxDecompressedBytes: opts.maxDecompressedBytes });
  } catch (e) {
    return await failReport(opts.keys ?? null, keysPinned, status, e instanceof VerifyError ? e : bad(), input);
  }

  status.files = entries.length;
  const byName = new Map(entries.map((e) => [e.name, e.data]));
  const want = ['README.txt', 'keys.json', ...(byName.has('timestamps.json') ? ['timestamps.json'] : []), 'deeds.jsonl', 'manifest.json', ...(byName.has('manifest.seal.json') ? ['manifest.seal.json'] : [])];
  if (entries.length !== want.length || entries.some((e, i) => e.name !== want[i] || e.data.length > limitOf(e.name))) {
    return await failReport(opts.keys ?? null, keysPinned, status, bad(), input);
  }

  let keys: SealKeySet;
  try {
    const bk = await parseKeySet(byName.get('keys.json')!);
    keys = opts.keys ?? bk;
  } catch (e) {
    if (e instanceof UnsupportedError) throw e;
    return await failReport(opts.keys ?? null, keysPinned, status, e instanceof VerifyError ? e : bad(), `${input}:keys.json`);
  }

  const mfBytes = byName.get('manifest.json')!;
  let mf: ReturnType<typeof checkManifest>;
  try {
    mf = checkManifest(mfBytes, byName.has('timestamps.json'));
    for (const fn of Object.keys(mf.files)) {
      const fb = byName.get(fn)!, spec = mf.files[fn]!;
      if (fb.length !== spec.bytes || (await sha256Hex(fb)) !== spec.sha256) throw bad();
    }
    const db = byName.get('deeds.jsonl')!;
    let nl = 0;
    for (let i = 0; i < db.length; i++) if (db[i] === 10) nl++;
    if (nl !== mf.files['deeds.jsonl']!.lines) throw bad();
  } catch (e) {
    return await failReport(keys, keysPinned, status, e instanceof VerifyError ? e : bad(), input);
  }

  const vOpts: VerifyOptions = { org: mf.org, keysPinned, keySource: opts.keySource ?? (keysPinned ? 'caller' : 'bundle') };
  if (opts.strict !== undefined) vOpts.strict = opts.strict;
  if (opts.all !== undefined) vOpts.all = opts.all;
  if (mf.anchor[0] === 'deed') vOpts.anchor = { seq: mf.anchor[1], bodyHash: mf.anchor[2] };
  if (opts.onProgress !== undefined) vOpts.onProgress = opts.onProgress;

  const verifier = new Verifier(keys, vOpts);
  const lines = splitLines(byName.get('deeds.jsonl')!);
  await verifier.chain(lines, `${input}:deeds.jsonl`);
  const pre = await verifier.report();
  let lastId = '';
  if (!pre.failures.length && lines.length) {
    try { lastId = String(JSON.parse(new TextDecoder().decode(lines[lines.length - 1]!))?.body?.deed_id ?? ''); } catch { /* ignore */ }
  }
  if (!pre.failures.length) {
    if (pre.intact !== mf.rng[2] || pre.first_seq !== mf.rng[0] || pre.last_seq !== mf.rng[1] || pre.from !== mf.rng[3] || pre.to !== mf.rng[4] || pre.last_seq !== mf.head[0] || pre.chain.anchor.body_hash !== mf.anchor[2] || (lastId && lastId !== mf.head[1]) || ['action', 'admin', 'amendment'].some((k) => (pre.kinds[k] ?? 0) !== (mf.kinds[k] ?? 0))) {
      verifier.fail({ ...failureFrom(bad()), input });
    } else status.manifest = 'ok';
  } else status.manifest = 'ok';

  const sealBytes = byName.get('manifest.seal.json');
  if (sealBytes) {
    try {
      const bs = parseSeal(sealBytes);
      status.sealed_by = bs.seals[0]!.seal_key_id;
      if (bs.v === 2) status.sealed_by_keys = bs.seals.map((s) => s.seal_key_id);
      await verifySeal(bs, mfBytes, keys, mf.createdMs);
      status.manifest_seal = 'ok';
    } catch (e) {
      const ve = e instanceof VerifyError ? e : bad();
      status.manifest_seal = ve.code === 'bundle_seal_invalid' ? 'invalid' : 'missing';
      verifier.fail({ ...failureFrom(ve), input: `${input}:manifest.seal.json` });
    }
  }

  verifier.setBundle(status);
  const out = await verifier.report();
  const warnIfMissing = (present: boolean, code: string, vars?: Record<string, string>) => {
    if (!present && !out.warnings.some((x) => x.code === code)) {
      const w = warningMessage(code, vars);
      out.warnings[code === 'keys_not_pinned' ? 'unshift' : 'push']({ code, message: w.sentence, next: w.next });
    }
  };
  warnIfMissing(keysPinned, 'keys_not_pinned', { keys_url: (keys.issuer.replace(/\/+$/, '') || 'https://deedglass.example') + '/.well-known/deedglass/keys.json' });
  warnIfMissing(Boolean(sealBytes), 'manifest_unsealed');
  return out;
}
