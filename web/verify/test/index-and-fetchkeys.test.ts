import { afterEach, describe, expect, it, vi } from 'vitest';
import { parseKeySet, splitLines, verifyDeed, verifyDeeds } from '../src/index.js';
import { fetchKeys, FetchKeysError, keysURL, KEYS_MAX } from '../src/ui/fetchkeys.js';
import { readBytes } from './helpers.js';

describe('index convenience wrappers', () => {
  it('verifyDeed and verifyDeeds verify genesis-20.jsonl', async () => {
    const keys = await parseKeySet(readBytes('testdata/deeds/keys/test-keys.json'));
    const lines = splitLines(readBytes('testdata/deeds/chains/genesis-20.jsonl'));
    expect(lines.length).toBe(20);
    const single = await verifyDeed(lines[0]!, keys, { strict: true });
    expect(single.seq).toBe(1);
    const rep = await verifyDeeds(lines, keys, { strict: true, keysPinned: true });
    expect(rep.result).toBe('valid');
    expect(rep.deeds).toBe(20);
  });
});

describe('keysURL and fetchKeys', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('validates allowed URLs', () => {
    expect(keysURL('https://example.org/keys.json')?.href).toBe('https://example.org/keys.json');
    expect(keysURL('http://127.0.0.1:4180/.well-known/deedglass/keys.json')?.hostname).toBe('127.0.0.1');
    expect(keysURL('http://localhost:8080/keys.json')?.hostname).toBe('localhost');
    expect(keysURL('http://example.org/keys.json')).toBeNull();
    expect(keysURL('https://user:pass@example.org/keys.json')).toBeNull();
    expect(keysURL('not a url')).toBeNull();
  });

  it('reads key bytes and rejects oversize, non-OK, and empty responses', async () => {
    const url = new URL('https://example.org/keys.json');
    vi.stubGlobal('fetch', vi.fn(async () => new Response(new Uint8Array([123, 125]), { status: 200 })));
    expect(await fetchKeys(url)).toEqual(new Uint8Array([123, 125]));

    vi.stubGlobal('fetch', vi.fn(async () => new Response('nope', { status: 404 })));
    await expect(fetchKeys(url)).rejects.toThrow(FetchKeysError);

    vi.stubGlobal('fetch', vi.fn(async () => new Response(null, { status: 200 })));
    await expect(fetchKeys(url)).rejects.toThrow(FetchKeysError);

    vi.stubGlobal('fetch', vi.fn(async () => new Response(new Uint8Array(KEYS_MAX + 1), { status: 200 })));
    await expect(fetchKeys(url)).rejects.toThrow(/1 MiB/);

    vi.stubGlobal('fetch', vi.fn(async () => { throw new Error('network down'); }));
    await expect(fetchKeys(url)).rejects.toThrow(FetchKeysError);
  });
});
