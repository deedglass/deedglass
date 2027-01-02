import { readdirSync } from 'node:fs';
import { gunzipSync, gzipSync } from 'node:zlib';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { VerifyError, parseKeySet, untarGzip, verifyBundle } from '../src/index.js';
import { readBytes, readText, repo } from './helpers.js';

interface TarSpec {
  name: string;
  data: Uint8Array | string;
  typeflag?: string;
  linkname?: string;
  prefix?: string;
  corruptChecksum?: boolean;
  paxPath?: string;
  paxGlobalPath?: string;
  gnuLongName?: string;
}

const te = new TextEncoder();

function octalField(val: number, width: number): Uint8Array {
  const s = val.toString(8).padStart(width - 1, '0') + '\0';
  return te.encode(s);
}

function ustarHeader(opts: {
  name: string;
  size: number;
  typeflag?: string;
  linkname?: string;
  prefix?: string;
  corruptChecksum?: boolean;
}): Uint8Array {
  const hdr = new Uint8Array(512);
  const nameBytes = te.encode(opts.name);
  hdr.set(nameBytes.subarray(0, 100), 0);
  hdr.set(te.encode('0000644\0'), 100);
  hdr.set(te.encode('0000000\0'), 108);
  hdr.set(te.encode('0000000\0'), 116);
  hdr.set(octalField(opts.size, 12), 124);
  hdr.set(octalField(1700000000, 12), 136);
  hdr.fill(0x20, 148, 156); // chksum placeholder
  hdr[156] = (opts.typeflag ?? '0').charCodeAt(0);
  if (opts.linkname) hdr.set(te.encode(opts.linkname).subarray(0, 100), 157);
  hdr.set(te.encode('ustar\0'), 257);
  hdr.set(te.encode('00'), 263);
  if (opts.prefix) hdr.set(te.encode(opts.prefix).subarray(0, 155), 345);
  let sum = 0;
  for (let i = 0; i < 512; i++) sum += hdr[i]!;
  if (opts.corruptChecksum) sum ^= 0x55;
  hdr.set(te.encode(sum.toString(8).padStart(6, '0') + '\0 '), 148);
  return hdr;
}

function paxRecord(key: string, val: string): Uint8Array {
  const body = ` ${key}=${val}\n`;
  let len = body.length + 1;
  while (String(len).length + body.length !== len) {
    len = String(len).length + body.length;
  }
  return te.encode(`${len}${body}`);
}

function pushBlock(parts: Uint8Array[], hdr: Uint8Array, data: Uint8Array): void {
  parts.push(hdr, data);
  const rem = data.length % 512;
  if (rem !== 0) parts.push(new Uint8Array(512 - rem));
}

function buildTarGzip(specs: TarSpec[]): Uint8Array {
  const parts: Uint8Array[] = [];
  for (const s of specs) {
    const data = typeof s.data === 'string' ? te.encode(s.data) : s.data;
    if (s.paxGlobalPath !== undefined) {
      const pax = paxRecord('path', s.paxGlobalPath);
      pushBlock(parts, ustarHeader({ name: 'pax_global_header', size: pax.length, typeflag: 'g' }), pax);
    }
    if (s.paxPath !== undefined) {
      const pax = paxRecord('path', s.paxPath);
      pushBlock(parts, ustarHeader({ name: 'PaxHeaders.0/file', size: pax.length, typeflag: 'x' }), pax);
    }
    if (s.gnuLongName !== undefined) {
      const ln = te.encode(s.gnuLongName + '\0');
      pushBlock(parts, ustarHeader({ name: '././@LongLink', size: ln.length, typeflag: 'L' }), ln);
    }
    pushBlock(
      parts,
      ustarHeader({
        name: s.name,
        size: data.length,
        typeflag: s.typeflag,
        linkname: s.linkname,
        prefix: s.prefix,
        corruptChecksum: s.corruptChecksum,
      }),
      data,
    );
  }
  parts.push(new Uint8Array(1024));
  const total = parts.reduce((n, p) => n + p.length, 0);
  const raw = new Uint8Array(total);
  let off = 0;
  for (const p of parts) {
    raw.set(p, off);
    off += p.length;
  }
  return new Uint8Array(gzipSync(raw));
}

function cloneEntries(gzipBytes: Uint8Array): { name: string; data: Uint8Array }[] {
  const raw = new Uint8Array(gunzipSync(gzipBytes));
  const out: { name: string; data: Uint8Array }[] = [];
  let off = 0;
  while (off + 512 <= raw.length) {
    const hdr = raw.subarray(off, off + 512);
    if (hdr.every((b) => b === 0)) break;
    const end = hdr.subarray(0, 100).indexOf(0);
    const name = new TextDecoder().decode(hdr.subarray(0, end < 0 ? 100 : end));
    const szStr = new TextDecoder().decode(hdr.subarray(124, 136)).replace(/\0.*$/, '').trim();
    const size = parseInt(szStr || '0', 8);
    off += 512;
    out.push({ name, data: raw.slice(off, off + size) });
    off += Math.ceil(size / 512) * 512;
  }
  return out;
}

// Deterministic v2 dual-sealed (Ed25519 + ML-DSA-65) 2-deed bundle built with archive.Writer.CloseDual
// and testdata/deeds/v2/keys.json.
const V2_DUAL_BUNDLE_B64 =
  'H4sIAAAAAAAA/+z8167tWJI2ivV1PsXCupEEbFbTmy1BAL2Z5OSkmzSSQNB779mo59K9nkxYOzPL/VX1V/2nu06fgxz7Yi9ychjGFxEcGF9EmDzNafzv1nP9t/+yBoIgiKPov4E/t7/8H8JB7N8gDMYInIAQFPw3EAIJDP+3D/DXAf4r27as0fxv4P/muf7ipX69/d+9cVmWFm20LB9plqUf8danbfbTT/CPy+VjyaL26/b1Ua7ruHz/939Pf+3wu+yMurHNfhrm4mOYixCEOuQ8c7CDs6brCLiG971ZcGzCPv5//9+PJZs+oI91+IB/gkEYByAQAOGffnLLaP2olo+qX6o0++nj53l/Vy9D3378oQ199utSvn7/GLP5o6367NtH1f8YeZjTbP7p46PJrp87/9rz699a/tz7x68f69eMvwy2lln308dHF/VVni3rn/VMhq1fl28fedVmH2W0lNnyEfXpj9GSMqr6jzKL0j/t/TXor0N8PZWd4zCv2fx/+VmOH8OezX8+108/sWWWNB/V+vF/7YePKPkx6bePfvjos/UY5uYjO5NsXD/ybE3Kqi9+TP/1Hv+3X2T1A4uPPZur/Pr4f6xltfxY8f/z4//909drAMDXw38bvX//3ZG1LdD0w9H/8dd//4Mcf0Eo+jHXx5wlw5wuP318uGWVlB9RkfXrR5SsWfrtIx/mj6Mcum8fx5eI12FoP+ao/7r8enYc2iq5PtIsqdIs/fbTxw9p/vxomX241dpny/KxRMfvPl7R1Q5RunxEc/bRD+tH1Sft9tXtY+jb6yOtimxZl9/9qj/rRzpky48nl3I4fqwvW8ts/oj6r+VVQ/9xRMvHUS3Z7z4eXxL5WeE+fgjsZ63/SIYu+8jnofta0E8ff8Dv//4xVv3XvY9qWbYfeI5b3FZLmaU/69TXq0fbWmb9WiXVev3up5+sMUu+/1HuQ7L87o/CT4buh7CXf1/GLPnpV2P836H9Aehfb/zL/T+E4zD8F/4fghDkN///r/D///H5s05/fv/8mz7i89vnl5p8fv9//cfnlzHt0ZqlYbR+fv/8oyu3QeI7CH4Hwd+BIBh8fvuM2uLz+yefwhgGUZ/fPqv08/vn0vzxM4GMM5kQ2TlHCbVE83l+fvusj+bz+398JvP+Z32bf6hzs16f3z/1x+vz2+e2ZF89quLz2+f5+f2zCUaf1zrDpIy6pFMYnq1nhb1C4NLfsidPfAjJCEzHied//v7b5xDXWfL1gl+OO2yy6/Pb5w+bT35c/HPjffucs7Waf5FZv7Xt1519aP6aFMk/l+KyRuu2fH7/tcPnt8+13Lp4nKv+q+tSRjCGf8/TPCZiIiURHAFzPEojKMVAEEwhBCUoGMfgnIwglIqgKKfALMIiOE0xFMYxKIYgCP78/be/iy35T2ILJfNerymMdsXUd0VU/jPY/rXOfw/bkb+dmzB0/cVBBLTdy4HR1vL0H02KORP6oO4EfRlOA2fkP4TtPzPen2P7ZzKjvmQG/UFmf4r4zzrwJ9j+GOJvYYvHUAqjEZrlaYJQMAJSIJaBCQwRIIXkaAqlWIaAUJRgcEJlBI5EBIFkJI6mFJIjyP8StpYqAZxFA5ZEwwAEk8tfQxm7r6NY+2O58WnJqW7+I8p/e5TmHxrmZ7zpH7Y8bvHn909SBxZ1oTmREMl8U68MVNBUBV4+vjjJUAwPt3hOIJ+7CflnOvKPIP7Pjf33rfkvsP1hVNnfgDYD4TzGEjgm0wxNiIhCsCzBiQTJY5SIMjKiYBgGUwTKEJjAYSwFUyIjsTTD4IiIMOx/Bu0PFQSxf9hs4RiOc3DsiWVJiKOM43/GbP9a579nts9gXl1keT3qVXoMZXZnzUM6kjJ27LQngsd8OWI/yA6bO/8QiP/MeP+ZICIpQhJ4nkcJCGZRghBoDGZ4hhEIRkBkluZJQuAIESUZRGY5CkZIkiQoBSc5RcY5Dv5DIMJ/YZ+a+sM8ceyvwYgeN9kdKVYS+AhSfU/8pV3+ae/mH+r+P9rjwNoQlV0hZ4rDxMDKs2p0W9wO1tGzdld06R2XsNE78Kl71j3Oal0Sj7TiyuShDFQkBmHdpaDkGLpwhP7UQpcrYRIrij2Ecc8sn5TLZ8+ruWB3SEeWCItrOYagiWFGwBbgXZDeySIVrCBi5rt1jYXPRDTk0D5IDsyYFj5zPTYKy9xC4VAGg9OwjIH0w62Uccub0gAyDMnFLlarSposL1R9R2z9Rz0zIHs1PRm9q+wibXTKWZWS4aNIwvOpFKmeCuG2ONjMsA9wPiAfS3MEdN8QptkWJfilYDdRGD27xV57Dnb1JBrKtff5SpMdsh+CJiippmSrSrQiAaXWC3uCQcpSdHasTOVIh2sNE4Wi8dt5VRmuKANudFkcxLEtem9h1UsreRoEjdQvJMiugQu6iaebgUfqYuwb95mOfubF2zTKUzYxN3xDUYd7UANyB78ZrxXan0/FkhEzLxn81Xs4h9ouj0UDM9cJwQFDF2ebAaBU0L5Z6SYALXBWCwxAQLNaB2Zdn2h73KmspVDGSndk88o06drotQwVDmmMRRCgTGZzGIboYxWXBAdwqVLUK/JVY2Wo2PGER8dUtfnsDjy0rQ1LLKrBm867CbfCU9B9ubLPaaR+38xmVpsEvBeLM2mHUypnSmyFk9/GkXXFvJ3g0EiHP6QpgfYds3iu4mrvehWJdKX6enmYLZaWk0zjjSjvlyCmca/4MD3rM3i9EI/dfSeJKxZttYSKINl9gw9MH1dQpru8k0TiDBp2v5LiQSEAyUnCHWq0y4XNlaSRsXAvwYVkF4pdSguVDDLLBOr31y6nyNx2NBcRCKXo4J02tgKh+hM3BI4OHx7Sxoc/tg1CX5Lp7AeZi8nQ7tM2NCYxl2Ap8Y2wDpkbvGeNxJvyEgX0ObxOkTq4etMtHOcV0LjDnd55yhwCvNU5f7ANYro44TIxLOM8EH/aa+gyG6hDwAb3oVWbBKHR6clhS9lGnueZlKfIz8Mh5fxI7RSQROTA1z13WeDd1HxrvemIVs07hvAevmjYJox1rFnhYcoj6LLZafFw8JAmWgnYhOanoQkHu83MjDFeJLdFSclV3BboCiydAAryjFHNyaGGzwM8oNAXYjE8YEmnqS0yGGnzBSFZcU7gEg2i9Wc+8FHZGZam1i6Uv8GDDazetvcjdmIrKv2G0/YwBKwcZqpTPqAYfKrrSxQ8oy/wzgkvAmEYDUEexoIagp/Hc1kZs9lgN84wHoo3NCYYb6frDBkAJiMgtvWV0JJTKET1vOhpo56po3J2alsN3Uq+d7e4vZwmElrCaHvtAHCxdPoh8VzNqtJji/FtlsbvRTnPszN75XIpyXAQEmfJaxg4uOvDPafut6WLlgtRCRPE6OA2Mq0B53N294VEx31s5Ue1Qxl6rSSMebKVvmQCu4NprSHOsfKi5Dem6PrOJbXS2pi5caYykwgcpAJ7nf37CgnN4d8jo+Zv3OfuZzW6xXbYPMM7nXpS3dlCa9LOwYjxaZzbVLMXLgqrvJwRCThY6P7qHzF2Uqrh6jPS3L4msHdlL9m8NaToX6v5CPkUYnNLzxq20JbXfPlVqke7r6pEGQoqkLzFjZQX12EtcAPzd11VblkU4s3el7GcoUu7ZEb7p8NisSUREOvSMzjMHT+QZXhnoMfa5/JEVjUdr3NqE+ES85wz5kWzR04KFPgJvNM53V8JF+u1Om/PhAHlTdW7c7MEXhAKWDHZ9xzxrVU5sAub6DhkanI6jxw6UkVG+gcdwsRW9nlDdoizT9cQsnVCzgpQrS0EgNTbPkhpJ4pYsn2jovbrOcbjXrvOpNIjmRwQ1ZLzeoegtx8dX9sjCRj3UtDWohkEuKXzRN5161OBJdyHa14jxGEeHQJKrHaB3HpBSKCSJNCu54OKFIeqbD/HJF4zHgVd6fFCAbwsb2QP8NZ0k+LhXvujStnt5aEnuO81ylCnS9fg9eabPBBkgLA80X++kLaCatIww8RyGkMgFf9dU0Thv58hb0qZhjfWcELOjMPUBIp3yHqHkU8kJDRwXj3JLmgnv2GGaExhyMh4uhBggjieJEE8Yxe1FRB8o7bMy8P+IsCYuwQu7hwitMrXAObSiFyAznVYP+YD/OKlsQmeedYJd14E6BgoiolyE90JDDsEOxANjo1hYDhxtb9dhT2YoG07RNYos5hdu2bkiuVBmhVZg+9NyqWDS/QaWULIMJp5AUHdDvHWy8KL6oBw2L3z0rTLfJvYA6rF9NSCMXvBXu3IyG09GWnMPCm1lBF4hjbcA9rK7jUPTRwglOPiYX4e2HlzGYQymfsLYOIukPdgN53ECKWM4graxh94OjQsng646g9uAB9LpRQ1nQ00JicUwi6FhZNZjRGiA6YgdGRJnd1rJiLbziaK4j6DsukXJMksNKakaNtdDH5ESIyqYwOX80tNINS223KMSknrgmwlnEQ+GQbMeVCgRssO0u2gdBADTIoBXNcV22SWKiYddD9oM/uNXE3luA4gZ5y7QAlFosxRzuqE0lenjJBuKNnAmM1KQyx6F7PjMAM7PS7n1JmxRaUnVM6hvmvgc8JNR+CS6XVgdua6+0FQ0Es2njhk6ieXem+QdBu7uafmvWFFQ/MMtGKaAUfJZaYV8sxagy+0z2+f25J9fv9cquIf2sr/trf8bW/5297yt73lb3vL3/aWv+0tf9tb/ra3/G1v+bf3lv95R7k4FYEJQuIxhUERARM4huEJjsAIRVEZDFFgDkVxQoE4RcRIisUYASMpnONZTkF4TCWfv////JWD6nDJ1i9KYkz/gQPe3//KzP5r2p+E2/x661/M/yMghoF/yf+jEPob//+v4f/jIb1+MAM/wmS+/kqGvs+SdZg/v38mQ/9HYgCK5yLZ12LMSaghlmb/lXyIkvVPnlrAM5kjiqAKsM4j7Iuoqfo169fwK4zqV4v85dZSFX2Wfn7Po3bJvn12Q/rFEhXRmh3RV885m7ZsWcOfQ37+aKo5FcE4FuEwgVEkSIFZGhFIDlM4iKMxlMYYlRAwhUUoghM5kVAECZIgGeUwhBAxlH5xGl8RSl9077CsxZx9hTtkybZmX2RTlHZV/+tKf0Q5fQnmB1MSFX/6rjuadRNFRmA9klNN3Z/fPvuo+3qFuGrbqi+An3t/jdllfbr8YdBxnIc9an+9ToblxxxR9xUC9vkdgsFvn8k2z1mfXJ/fP7cl/VrYl72GP9bx46+fF9IjF5THOLpQ6FkWfTNmHfL57fPn9/kF1GyehzlMfoj35xnzqv8RwvQ/OiTyO0Z9x6jfkSj0RRu20fq1iLBbPr+j0Bcky9b+j4iQMUmCJIwiaQbGOJ7nJIllOUGBMETieYLGCBHnGZzGMQ5TIJGBCAglWE4QGIIiaBx9/vDS8/p3V/QXURHLliRZlmY/ZPMjkuV/5l+/CK/+F539Es23z6EP46yM2jwc8h+CnsM5y7+Pc3V9rWmYvxizvx/g+MUn/whv+0IwzZJq+Rr6+2fUtsPxq5GMQ/snioNcCVYv1IFQ8Lyc5Pz5B93P+nyYk69P1Ly12c9g/xgI+FWlfv6SfJHpezZ/TfWLYf2KBETGKE4SaUSmIIZSaJokYJQmWETmXxRkhlPgV5AIlpN5FKExBlFRkqQpCGUQFiMx9icD/5h93P9k4RkJdcWyL3lSI0t5foUXfI5ztv/FGigEz1EETyA4JSA0wTA0BVGCzHAIAbMcRCmIzNAkRhI4iiKSghAES6kMB+OUSKk8+VrDr9/PXyKP/nny+vff/hrh+Q/wnV+f8SWbPr9DX/8vv6C5ZAtA5MiXUuyf3+Fvn8fPMYs/g75GVfs/2AQBYygCohCKZAgeoRkE4gkGYxmCxQSaISCFQxCCJVEOQglEwTgKJVSGIzAcESiUIl9eqs32rP38/qnCXyqSreWQ/qnTGothW8fta4OxZ3Na/dh5vHlTFmSe+/z977/9cPB/AQ4CIRlCQuhX0BBJxhgeUQQOJRCYQzCOJ0iWEige41COYglMpGREJVQEk0ic4iSMweivUvyf+6A/bIa+Hv0F07+O5xfaX9r/M8Df3+Q1Yz7d2q3Azrn1bHjq8sUKqLlQ18XV3dmIlq1ZYzsRZZ6AtFZF6phQn3lLJfI9L2iByufWxg2w7/uvvn++QOb4ZZ4vrQr/lxXol5V2LZAuEYBj3/M2CbGYYEm+G90oVnaNJF8KLjEba9o099ytwrI1fRNegYx2q9M9Tu8hPcjlXpocrrPakXvpjgRZZqbXLogIdOO1e2v38+ULt2m81SW7CUO2Ri5JetjlthK0yP1a+m1WH8rYuSojVVTzej60KA+HwXYN5z5zp1bsyZXZB6XvZ+R1/NhUL3sHqf7BW3rp1pnVkupyRQrdWWWalEkSF+LZcDl7Hmba4NtjyzwGPFIowd4130Y3BiNFz3u0X4dv0XdSFKlA6NwyL7L5WSAswxgnm4+99XRpN3sAfPnwYSEN98rDfX8RoGeH2y/IMQB7Q5uWcIEIh/2D1eZgMijOIgrt/Wrs20e2Begq2ExtWjQlfZiaZe81sBVT0A1ykdAf2Cy3g9bt4DUtqW2HgIXkbQy7zuIgPfs2p8j23arM6Ry01W5IL5pYiBbkUFUK4EpRLw5AcGxhjgRq59C/ILUc4labxZxc1JmhG89URSGUj/AUppNleVGrBRx4VEOShPtVK6NMWAVXkhhrlL5OD71QJk3tIxMZGQVcwrEM0YaiQ63E1q2IDCfn4ccsGs+GnQOqrd6cmCXcwOEUmlUoIB5y3LzHh45xnbBtjggAWbs3p1dz2ZvtFlkpn4JWiQEJQmgd1NPkLmr8QgUra3ro1h6acUPLU7KpwPZa2JX7vgJiWLFMknxR4nrOCmTzu3fInTxFK3mRNoJLNFzyhVx7gaxAPM0FpEnQq6eGlNu4QHrxMsJINEJbzPB0wfCtvHuOH3ra1vktL/V20sTTJPUHyQJh5wixZojoQx0BYBH8u0oWK0WLTI04jxpiRHudXIc/1rkoeS4dpwRudJtwqZOfTLPDjD31nE1g7EBoJ9GKAvg0xELRmNGac3317L0CmbfYNhV9lvQ5+AdeI08gD1kta2MaJyTa9cZXtALNLqvnJjtgBWaOhDcPY+DkfFJXKjoHbYGVnhSIgGvT1LNS17GBR9xVVHhHw1t36pmpGgestbYIZYJ3hqelGC/rsT1FKpG0hKXECoVZ0ZuRV9jqK/XeZz0G6ayBYi1zgYKW/P1Qoaaozq4YcLq+hJVC5qTYwtwGZued7wyOeScPvNP9ISbKM9kYIIfYi/Ofols9rgcyv9ZUi+JLW8tIieSMLQO6OXIzAvlZrbjRL8lQ6jeVxkJ5LKqtaO7pGOcDHs0HwE1uEMm37GLVXflv5K2mNkTU+kJeJdhFWhd1LQap0xGmCIopNnbSjxS0O9/kB0OiXxgEA/x0UnzVzq5H40rVoYr1Virb51RpVrXFoDrbl0YYHBTFyeEDfeMjWiRR0JoQxoeSa/O6BCNxJtFD0LyUp83Dnc8MwdnY5kQ86Cp8zqhxwtW4sjwdOs5QuH2mS2tVIhw3PIAaGmxyT8Oc9KbqANf2SQaYBAokLaViEQOyS4ZXKRbCFvnrJlj7Q3wgOKrlm3ZZD2cL7DbXvbELlNFwxRxVbvxsJjLiQzlhGql/SOkT2iHKsm9J5wD5JGBS5iNaLOpJ5jRjcykzu5zy2SNltB7z827boLqnvIO2+2nD6HFwoEfS5Fm+UknG3mi2FRGe4DuHQfLFbOWe3Vjh0rs7Jq/3wkuNCpHL6woYFjCiWrfpmzVJwesYssS9rgCnPmCLfeGjvg5qF+KfLeZuRl42os1h8AaS4oSui2MVprrnu9Y1t2QJ0Ije0w6edSFXnVDfuQ/tCzCDjB6UWTu9eI+kIJ1UXFYKHZUoxkvJ33OmSBp382mygh7jyixNSHbxTPkxQJxpwK0m8l+mCBVCD2wqQhOSgdLXgz/0rRuk+rClR3YKVFnF2xSGmISr6ww70lF3K80/FcOlK+AFVW/m0ci26i7mJqDEZuZ+QOXpCpaFKyrRu6mPFeWH1zujuiyv76Vv946X9fF0qCHknq+hY1BzDQA+NS2WQFuiginJWNl+YCRsU9P1YMHyCnIyZFsMzh0jTOD1TUQAZWK+0F5G/2QINdWb4ihbDn06uzII13zQqgNAvWWBFUbNXtNbNwvLopA1mKKFVUXHBuRF/V4Whp8nqaMGjPGG6drHrAjd56qNktxzJ8fONR859NHdj7oyGuB5ohZcR/Igzq/QQrf04WkqozqKAlXWW7vFtihHurZrXEhlh6GEnGP9qBLX6hkHoIv34HKc1Vl49hbBVEgeGMqooCmFycYn7Yk8JuKUmtaDvKHljGeYU/KCKPHzgKtlPnhtZl/2wjNKGjuOw7/nZMx8/UygqWsZ8y2JWaMq1zrwUQvJNrrI01aIhkAUxg5ohNLDRgM9Q1owzWry4T1uio6effhV7NKdBAUf7G6pOxOMWptnz9Y7zd5GtGq4TMSWl+uUv7VqIA66RYKpQR3toNAIY0uzbh5rlXM50lUwjCu0Kep0EWpPE3Si+pXci1JiFp+skH6V3DKVTzII1idBsqi4RuRePkGD2Es+DO2lcfN3kZ01bkREAXMInC3i48mcnQyZgUvUriyPNMqFknTxxLOQOvFBvWGLZXb1ZLbB0kV5qT2kGa6r6dIXonkPWPOJIqGidr/ZvSj1GiGTUZPRAgOcF4UXD40fnIcMdZvxarPeYbzqzcTQTcLbSNVk09LPLjEqdW7hx44izViP5AazNK0rG47MlXgH7SXfXDaPB4La9Om71ao6oalKrVR32yBW3Hhhp35y2C3nNu9t5+zUVNAdbPuCHpdxg89+AsFcLgS3QF44yDexuWOv83GKHoGJjFJKmUF7ZWhc5z3JRTK/yH0HKFfmYhegqH7iCvDkiEbPzMDOm6Bto508F/yVHxcUH8mirE+eKjeEkII9tSxEpsGpGy4yQt8vz7mdydmkqtOim0EY+wEehQkJYc/5h2kivJ6Ez+tEw4E+H+62DYY7t6YuTY2qZw/mOL0xN9oCLJloAbvj8R5yDQ89MFB6CrnhRS3L4rj4/vneWj8TXYAEZ1XnFksWxnLGmzK2kp48IIz1UwyguB4SGloLeM5ut2Nkmcsolt69lfoxy8MWNKG8te6YBteOQ8sQoOKM2iN5poEQ+/P62s9W3S7MfWJ3ndHZayhpHtdeC98OZ1DP3fKYXusu8wLcQlQtOe+LACcMYW3DR07mqSlwJpq3NL9jhlQLRbfzM5IfCyiHcRAmLNKC5sByvZPzs4eJb9x9OOWNzf5bk1YkfeKmMWlxCPEujIFbZ4ryzoKD97oWNeSo0OLNw5OtxHp4pHHir6rXbAqDJ8BOV58pqgFXx0fB98aA8BcK7+arRMxHK5a4A4yLbCvEntDEUVXEaZ+YjvB+974YOsb6WwdtRHsr1ZsWCgMm5HF1EfaUzcSbxvCJmDzQO0kzdi3LHCDEejTy5nGgN3nTXEpJjJZcrhk3y17JeJojZMdMsQMk7fO7FoAH1/UC5obOKoHzS1QKxeeEoIjMtzu+pk2/d7jGkddhyqEth82sUK+YpDrwwkJVfWl2AHNpRKIFHPL0IuBPcnsfjPOiZ9xKCEV+S0Cw3eHquzc19grzfjNspo42+Nbp4EXUk7YLIbElMXYIi1g5juaWgZOw8zlFGnxNVAuEVCMepreLYyK8zGcgDUuea+twKwuVyCaBhqK6E4uA8CciSxL1QK/eu0FQ4UnmEOWd17c39nrOVJJz4UCWMZepKiIecI03/di78HQkXg/ep7evHUVGxsq8HnonMZNT5uZ0zi89Z5aFeqanHhG6NJDUO7SpM9oe3AOGrFlslxdBXgkguJ0LRtnF1OtzqBMhfAH2zSWlybAudOYlZsPL5WlTm5ipXA40TJVPxeSI55OAxvIoKx/x1D6EC3BMPIinx7xO5SN5PK3X4el4bo64XKGInJLZIW1FfDyMGn0dqK1NQJEDBh1XPeMZ1mM/LLmhqrN3LrWUS2eWMQ815ObV3jueherEDmLPKSJeC3mIjCiLXJhqYpd6W2whtLeZORQpCzKQFCvaeFswqB7zIPA37bvNS0gMoggZJ77U93u1Au9ChnQFKGatPIAvX/DIdUww2H4YvpWLxiNGlyFQZx0SaFXQLZJFVXQXJRwiF4swnAe6PDESUMfTV0mjYXAQVV9B8gRa/101NPryyYLCbOZNJNIlIwTqI1RNMcrInDUqHPziC6Mp5zOu4yOtrClP0BbbUVixrNIasiRy61ybcZLJ1xkWP17B7TtC9mSjXuse76czathookR4QFsWhUnaXcjrdWbRKYjHuEPBSTzGl9wrTRFqc9jjxEXdpkbBoZNudpAsakO4UGwTME/UqRIpw3o0pSmPpr08hiTHJPnkDF4OeCDEFdW6gdZonVXXMk2kgeQ1z6MvGP2OWfFYCMOMKX3tZTBLuJn9CmXh2ZuGMexV3PvJoQmHU8APKp6fRrgAuRaKuKDxVCuvdrAkCoa93lG+9bn7NPjwOUYmS+D1JCkzeNutgmYr+TKccUjJHectfn2KtaW7JZ7LrrqSaqO1MSnAorvTNE3TNE3TNE3TNE3TNE3TNE3TNM0UoC0xZP357XPJojZssiv8h07mfv/TfwFnAe9Zeo9omaE1upIr0f+XcBYwTqEIRaFYBiYIlGM4SFIwlKdgRMRxjmBoluYoCkdoQlAYBWcJBKFwnIJxhMZIROT/J+Ms4Ciuu6Opqa7Hy52o9/8tnAX1Sxbbfx/O4g8r+l/nLKDfOIt/JWfxn3As/t+As4D/z8lZxDAGphFIEniC4RiC50lGJAkZERlEpgiIRwQOgxmJ4ylIZNhXQjQcpwSCgjgB5wlG/XXO4q/5oP9lzkKQITI6UoRQnlga5oEgjfcctmtmIXRNzUmh3kpDBVB4oc8EPyw8fcqwdb3ZW9AKFsUmHAFp8CZHj+Stk3MUI1KZ4r+GsyiWjQ62Ebdfb4A413kT7sBepjmgVXHyREdMZei9zVdimFNoKjPrj33QSRiyiyD7+BKtLOqPu1QkLNX3PEWu4qwGYpq6RBWf2X42Z8eMKjoXQammQ4IOurK5VfXA0vetPGhk26c4aqrAjyyoaezQw4gH6nWxGTy2bhG7J5jEr2Ny5KU6jeNx0bm+ZzCAtV7Iqps2nfs0evDpvBjvSaNuiyb3C/ChDvEyvW4DTrlGfD3KcoCVIdGiEn+IPDc84tRHe0Q5mCf37mPvZck9CHqzJifSrLZdZ5EP502FQ/R4xA8scEyCiwS7f7BknLBwfK64yAlksRDDQtJMheoNcZWeOA3ldnhQ97znUr01eA0QuEz8ixraKzMFRpbAp02NWFxTj5p6Ceo0JS+FfmKnutt+78AQCuSKzXlsO/mEzfMDGw3qS9cHJCAwLYDfCOsCXmIS4oappXbh7yWxrAWdGE3VID4uT0S0Jus1Ry/6iZYzlXHOYawgNhhqtu8vACVZIRrX3MERDO7GOMZeySBnlGwYAyDQOjvleSKgIm9B/WuxcS4S78l7DWvjnY6n548jFVH03baX+2w9oppzdU0zuwjxkE2ECXUW64G77/AQr70H+yaTG2gmnDlSedtbiZQrOlCcic26V1MMfFwJ6lpgF07o47Rw/ZAXAx5mRSBO5Mqk1rXwx0x817V8Clni0zvU9XgpF1PuVGKeiCpxMpMnK+tCaNrrOaIPDl5oTbSeUaqLfPSWXpWWEUBD6i9eeqxKiydvuffI2/Uth6ooeMvfEm5f5cPLkxPiC52YwusY0lAE62wnDWMCI3cj0yTUqLKlVNeGNXx6ejRhdy36fIg3V72wC7XfqVG8xyV+0xX1WomDHgfKsmYcJ21MxwWw2Gr9TcxPvGPGNJFfojZZz1raxGwc3oEIjXLnMC9bmpTcErYzj9+wWeaTSbogk50HkInyBUPPCc6fgLZNYAZuNpYISdIpbzYKVyrhF3lYp7iaBno4ByhQ8LGSZ3ZN4y7yVrceIaQa02rnGkBly/op71OMAYBB5qiMPaIGfZl4Gz9xz5+35wkLdKDB0TCSMasJ0cbrxBwthows98K++D28Nj1m1Zt2u1pnGNEl3RGLKQ5G8yHcvVIo3yBkP7G10Mca1jZi0x8BPMWKAEP8pXTY0EBanB8kqNAY4QjZyj1yYTNQ+k3fM9Eol+qFQiGELc7Oj8iRTb8BrdwV9h2wwIdZXcN7sXLZ8M13KwUDMUKdLA2ZbBVYLDE9JJJMj680lovDYu4g3ICTfVwEWjicSKY74trQHENSSTaSVyk2Fnl6A/Pe3Gr+ZfMB86RvSpck3tQoU1MJU086EZ89EMo25sal0c2hk6XPF8lKryGgGZFUEEceoRlH7REgnnu0vi1w7pUQPS7v9JpZwfhl23FUweeCiGQM9i4iNPhiqIIlpvmp6/zgTmFX0xsoeSRMZPdUy/sIyTPo5BEa8BJxURNShepisC/5OunCjhvHtgcreutZEoqeZ95lL1gN3yIPz2nYDYRo1Wk4ZoOgvwjQogf4IGCwZenwHqYOe+UuI2Z62kqGK97cAzhJdgtLh4tymYItXXxZTMEOLvkSH1OsAfVS5SLayQFgcKuBFFVKdL4N7j59sWqk0n74ZCuhU4IDQlf5SYq7Yzxa53F3M3BQUKLVwVYOyaNoQhsszhiyl5LYlLpYWKzmFLTIgeIZO3wFbVI834HEWO0FTcESG1TXqb3ZtZDj4xmruvk7UQWYVPzeFNLSHHkAZ7uEhx+yLi2z0DXVGeqlZrH55koBom9l+2oMv6aiJFs2skCtGVkUP3NLAnUcfMywnHvcMFvIQBH2lKRdxZi9OdOM2dcLrFUD2jrTTyX+aNgO86ehuDKJ0HZbZ6QL5amKBd5sxmzmvjHN3YFH0psrwceApD2c52vsueghDny3Q0lOVoWo8xA3IbE+G8KMC8JAP/gH9TTYmwrYqCqwtFxPrn/xLbngA5idMgLog0OeMHwdG5a+uzhF2JR17gq2HuOV5m9mxfw3BASQ3xds/8SfK1o999zD1LUr0wbzJg8awP4uTQ50u+Eud1xNSXwPl40ULGiA63tn0V4f065/5Sm5ZBG13hFGLpP6GkoxKJd63bGadVhNn7cDMHjeC/VW6ZnwQamdC+brm3dAZ0GLa8iSOtKHk14YJWnpjSE9hnhh6p3Fb5AsaJJkbjt8Kvlj4eoHNybvNtQJCo74Z8lNbLiwhJlQWWpHfBjs+s2ZvZyORkYgvBpzccwfvNpXDL/o0lHp4JUITZ0bhoIdPGlhz9JzWwQqSb+MNd72VFlsa2MHgTtwHqDEvQxyLF+iJQByKWNqs9NSVY2sPGMlDJ+H0cabdYB7VqCknRnP4lE17YEki/0qDGxJbJneIMC8MoPjo1mIAA3FYHeFUeR8b0JOXcSdX1fANvG79hTFo4qYJCyFQu03aBsuttMl5y1gd0S16klK1OjmgG/7QT1Q7+7ErMX6zWYJdqrVbNwRkTch8wjBEty1U5QhXNGhMK56M1Q7xWckP0hERMY82EKZ2IvWMC/lEw6l58gSck4RyavJ84eGD3hWpT0ZpfzgKowvKm29nCpCyIiwbzjkoTLuNnK0vUhog3nmshpPxjem6H3rKJUmIjqZZe74kSWPFxuItFgWbOzW3NMnLdPeobcQsFhe072MpwCpG5lK+Zkt29DtoEahhogIy+UUT5IhjlIKF5BDp5hepjztTcpL8dBzfo3lqb93idG7lJKpfEhEy6Q3P6WopQLL8nzlUEtzg19nmBx0ztTGPS3Quu3Zkq7MVk2+X21NgFu44jXVSdZ8QgzAUP5D0dMHLujGnOjqyA/PnaTTcWiKhd6NB3MkPqRHY3oDA4SnYIpwgZM1M2KWevImjxeowm9RcDuvQXjIv55ny+3M7SSeuwzp1aEytraEHMdKvmN3t8bF2o4DKPfmnbHDSb8txH4FUrI/Ay0y1InrAWNMyjwkHue4DgrXVaYHADLr1WjY1WN6IZVR0uV+tslOpBnvRZF+elSbW1X/2hvBA7ebR4npZb1DwN28lqLSyHMC2GlWUiOE+iAc/cXACJY5bx0XN7e3CGYQ/MtjeTBLL4Z1J0uCIUI5DLEJJxWeg9UaQciq+eb1AsV8JjDdARvvZnvi/SD9BzGjcvfyxEvF8Emr7X6J6fWGGQJQQRoagqa9MUyWhNgx1+45wjpHXm7aJ0iyyU4DLXRSB2ak60RXraZINF5k1FJwxZQBXCNZv4K1EZ+PyHjnmC8zL8va8VhIkxPDpcboomB/M7kzNalqOhmhYOS4wPdJLgsnkfiAqMzR8stauqXZH2eyuu9QCNMoGVRGA8K2lo+AfRtFsOsZcnc7P8Me7TzOQiQvcyIklEn6fiCZqQi12SBUYwkzZ9mx2xNbrApciTbTRRpz70l1J8pgty7OgDQ+IghqgNZSzbV5R+bDFjcTTPejnb3HDl0ChERHQwYSnQuJRHnr62jd7dhahbIMP8oXGhk6DPVvh6WR8imJz6jesAx4UpChT4BneD4tWgmqVakt6TyPWbS5hwaB1ptPm1yNiM8auxnD2Ruj0zGUGRfPJyLbMcSjut7AjmHwWOTnoEBnrQ/ReURnDm170WO4HDIOC+/jkkoLsbTp8YLwVMANqwm63Ut882Ltcw13QRPPZxppK+4tHEG9FBJ9EhCDq/D1TBeuYSaLWQeHrpV4ri6j8HMQLRJ6bnHo5iQVN7H4BN9GcAtRlEN91dzPR7qLkUCe6yFlWXSxk/WqQ4sSzchC12y/d2E/V81WHZqDREhuoTu691RgDpKqszoyefSmOLqgnSuK8lOnLdW0xNpmmNgCFuDW7WN78vg9LdX7EWmEfqpnBDOdHJq+IO1QkUIP+MwrtEb8/J0ltgqMVUVmII1CLNnkDem666tr0YBK8eONqloBa4REI+FTOPgcv4OjOzV2BgkS7lslUo91WVzrLMDIYaNRqf3V7Ruz71vuihGyeic6OgMhwi5lt0hlxLChOD2gTWmluve16mX3zFpRIIoETmWtJ2ovqvh09+qCDnoGYkhtRQ7IsvKAS/Rgub4TLtHX+DZN36UJxORpKtVjCdR4g+BqMJpZW3j6YTcqcJMasNyPYei1iB3mMLbWy4w1omn50Xk7g+I+0ZvBmvhJ7UCFpIdlEEuqjkJbF4dYxQ06NR4J6SAFeY8L9f3aRN+vzuAVTB0bAa9G7n7WHAfeUv06A32XrOpd4op4cbPk2Yq8H5rHPVWpRac+vSnxKK9ruJHj5QLxOl/DsppPk2hzGWimOmjqLOf3F32nfou/9+zsJsDFfbk4Wq1K5qHB+xpLXUo4J1G9V44YV1R+8PRFlAO5ebyP7Ueqb2vWh5RBRapSnQWTrTGKREhoweHAMqxxP99PbEq5jLYdFMslgLXMoo7YEKUTVbAMWG/WNhvjF36ea/MyaJqmaZqmaZqmaaakXclq1s9vn0sWtWGTXeE/dDL3+5/+7b9p+7NytL/e/Jfm/4AQgaJ/mf9D4Nhv+T//mvyfH7WMv46Doz4pv/iz//hrp6//CeH8v3AYRdZnS/VFBPw4rQZ//+3zq5Dy35j3P+HU95+hn34sCf6Kmk/m7G9m60F/kk3yVWx5+Vr8Hyupf13F1xfZ8Z0CoW+/vMoXvZYTIJTBUUamOR6jFBpTFIzhSYQlKQx+pcGkOERQOZGCBIomKYRHX3QEFeN5AkU4/iuZ9kvC3p/MA8E4Sn77/KqJvfw45v/DnASeUAmEoFmUYSmJEgkCUTiC4RQWQySaIkiW4DlCJBCBxigIw1AORniExhAIg1GO/MiG+kOR4D+ZkcAI8E+mwZEYAiEYxBEMiymCImEQjmESw/M0J2IcTlAQRNEIghIoppIcxvMkJzICTCk4/SpF+uPU/0s15uhH4tlXFlrXVV/CX7/YiT9QlH+oTvtHwufz+yf4O4j4HQik2f4HUu1/WtK2+pGN9cfEN/gPFCr4C/HZfWVufQf/tGLJ10jhz/Wiw1995z9OuM1RX2RfQvxR5/vHlHk1L2v4a7LJV/Xpv5+91Ea/Pg5/+1yHv0cb/v5Hngr0+3/I//+hePmvv/yr/D8EISD0F/4fxonf6v//S+r//8fnrxrwl44XRxAyzXAqRUE4BrOcgmMEBgkyg2EKyakESr/IWAKHcTyGQJyMEjCKMygC8a/StOjn3zCaLz37Zzi19610V8mhGezvTyRJC6YczNNtIJGNHIssMCJ5uqBheVZCZHRQL9Nc3QRvL6CBp6XCuVKQmGnUv5k1BlAhXjzQo43/Gk5trPn3G4TvV8HcJQUvWxouU6ncpbnKccjGQrtrPMLV7M29IVbsrvfCJN3AmzGS6SEljWhZNc2bFsIBmPOGzrvMWqnY4VIEusN2rFLsIkI08eB1Gt6onR9XQMGRZpj+OCBbFiUJx92gRxFqkqFYnuETV8qDgw+9fhXj6NRTEKnR8K72pXla04HjWAWJPb56MwR1ADlBdlHsWaPdlzxhmHK2t1v6h1asCM6cAobhxhMCRz9fHEWyTp1CHcOS34YUQOCoW2xiumHR6bgxSYMDRS/J1MLXXYDc1OO8rcKdw+LdU+YWNRKLDiqd9e3jbE+k/NYB4VimXh7vavG0HxoThhS4Oln9jlRWZQ6RpZun1pvK/Og3knA8AbKZqH0N9DShNkSmSVNlsVJo9DtyH+fj4RcEi24cVVPaNq1AT64a2sbeKag04wdcoPfGSy0VocHHym2vJoqS+uS63hyXIljVDuiASaTUOokKgZ1OhR16jJxvheFsxH9Lz21cJw/fa+0NQmGIGELYYHPI3Pqwt9pz3UfByYQMROWnT6SpIRbn8GoaAVJUkqDuwkYimH8kzAsa0f212rz7HAqsqSR+fAZWmuen3s+HpEvhonHALfVUKc+WmQtO57xaXkHOoSMZDvTF9eFDDZ9inq2i9PNB5+4TaQIDTlVEr8ngfrIr9Sh8o14NGAREVOFJTQefD40KNtd9QYXSV7aO2FY82i9siGnYNb1SKKi+Wg1D9WhYsdESuq4of4ecH2mmhq4Y86ofWO2o2ns1ZGJCIz22Zz8AxZ7q48v05sct1uxpUA5whUpC60f4LiQ6HWg61nPmaA2Nh2fcH1zjimfCUvH7QfikOVb8Zj/FQPUdUUChMRhVUpq4lhI3QjlQGnzTMYAxd8I3OULZBQ6gq/keyGQbUSBseXJQ0YE0pUExuahdpwidPXbSjU0xPSvKUMFF8oLxDq56TXuoPC6mFsNDrCez80VvtE437hHYqV79YDDvxQRFcwD2MRBVgnpSlp3pL9QmzV3iEbq6OcZA5qwkE/pSdAimBAtQrQtQkMd655OODiRcR3FRxEDuP55mrhxjf7OjYyXTXLFRoK8JFqsN5fAYyWAgwehNVGkCNGViNlGdL8yvydGMLSdW9HF0Y9ldFtz5hJSh2a7xz+OGFqTNRykKIbPmuSdptGH/bjav204Ow+VifS/u7GcHgu87eW7Jqwte3iEdbJSGFOyUlh6DLv0ckFmj+N1QsHq4S+mBgxBywQVZ58UuCg9+PdLDyaVrbuge8BG7CPSTuV+6cs9LIM50QMdbWxmPh44HclkkAJLzSffOckcChUjoL5Zk3XeHu5EIPx/hq+BkLefpJ3HF5kRKeA3ftqBBIzy21Cz17YOtNr+HnNlpAa/kdpHp9aJ8zy+QyE/BFlT1wgAyp8Q90W9evcrSKKDQLwBVBSYONM96KLVEeiKwGWfXhU87YwPSmRIBSVMtRMsOiHj4rRWCTUNCyrK6h8cDyfrrU77XeDC14Bm/o/IQMYFKXmJOGpiDarxmO/o1sb2rm6lPvhXVAp0qsJBEepYyADK4u+PybZxABPVADTsNpodKNjppC1BsiMvXJhvccG6qLDZm0z1J0Cns6+3XUdUTHIxOrpcE2q7vhIFsoCIVlQw0nWXqB9ABFOioa0hQ3XjQzoMhbWMAeIJWC7GkNqoNYdRyytzi2LuiK82wKyPuZhzNuBpjlsnX2bfqXCj6ioAsVqeXXpCqj1XNy3KxJRRc+slHfcw6d/2m09j1I7G+h3UAbKQSQdExHBireLSfnkB9GsTFvZvQfQlRIVfPR2TgBL/xXuYjh11oroUns5EvR721aBfKrwa5JF1NBiSrHZNXaMLIc5pBkklvjiWIcP6Jr9qNN7g0gIZ9svfrPd2shLnPMlUIzi9ECoxGUt32nVhbSrFeh7LWVVW67t2ME9ecLElxZ5bRofb0nCGDBt4EyCh8Xn0uigh5YyyrHwHhdb7Hahsha50zsiWLH84CNk5X5WDnmVainFeF3zEXtBkJhhXJVBakYD2AdvA7VF5nySkNqpXGAu7qY5UAEkT0XsXEcblhJQg5JA+EMZZBTLPVACox3qTUhVHPpqoYM28soKA1ls1b7F1qTAC8ulNXl8E2jmivV188eGO7LD25BChfPKOJceppx1pq2lY2IanlP2a8DsXastEtunoUOcwBHY6zIOCKaTSXAbdkoPiy8/YuXZJyF5xFP6jONTPLEqlMFomjHN5cvjOpzm49rAKP060T19C92Jw7iCj8PKE5hLUBNp7hV9EGo4oEtYu/UGCPARdUMUXNjARhwcriXRlM3mqfIIsC7lg/+aaeXz4nbfw11bl94tossGcZ9FQcOikmDAEtlzGwCsnsWFkt+xH+BjYJfxDPHauKwaZeJ9qUmfo4B0yAnRVJNFx9PS9mLslLsunwHgmQHQPo4VkVlVHlaV0sgbus9GBQ1p9JdA0WB6DcyhNTfycEGdcAIovb3ODXhcJHuRSpmKbM8+nuPFKTALbnc/LoMbehjCWhMu7F98CS9ep6q05SkBFLpeXxjsCWD4ZUAYUGUaJn7V2hKQHtbgWHxTyy8VE/rzpflVWtWbr2HKYNl/DGyMMZp14hcSqKphHZp4NMFZEQWBGnGyyRTHpI8obdfCa7lzYgnxS/6F6+GCnc4uI6umuLh2QVZhaWvo5Ck70S2BR6yXJYJ4rXm37VaLA1XjXwd+kA74m2nG0RmdN+ebuRPC0SvNVdFi88hCsDMsgyNswHerU4DmSJMnPSwaXUuac7yBuPBuKfKzKlCwXa75NYwqEdLRV4wJuKM0Z3d0XeEbGVEEFiAemWhItpk/ZLQbQIEZ11RYDinafNoxFv/MQhaEDIgqWVHoxX9aF6EVKehq0TiaEJzhMGIo3S1woODdQAwSYvPPtNXQmwtTBtQpkfidjznea7MnQE+05gNR1n9XDgZmR2QaXTbUOHVl2RK55f4sMJGAWfDt/yfeAdB3a40fy29uu7obTbTI2OcKAha9CZtIzYN0VZ5+NUWg4QKvM6UM+zYTEWzj0ew9QmI7gu154tXNrE5ZrnQnFYYzcRnmEhnW+GiD1mFAEWmtXfNLO+ipx39EQgqLvs2NQ7WKEaJQWUgI6xGQKVGAUaS6tKbfypoQCtZ8ZDHeCo4FAyKGccXuXAvxmlQgMY1Ll6nrZCM+3oGTFDm26zbeBCp8mduzJxL7LBXWrwXCJ7Kenz4FkMcoDONkJTsB/SO4fOciWHYMSOSgpQksHG/a1hbUwg5GmUCo+lhrYxwUp0zx5IjPG9YuB0sqcBGCy5e9U+h8KYz0MqgwMqtmPxdr25RoAg4QWDdhH10dXD0xDPcV2Px5rhHL4vTtJZ2BP2F/y5gh3HD1zheCJw3UgPS37GZhoMKAoLpEGvTDghG/4JEn57o1aOyCPieaXTPP3t4ICZlzIZ0tnzeB2NjnB5WcaxUWS07sDyHg+oKo+TMXs60tGBHg9DaAPCYxnufaox/bYpnA5mp51nkubmLZcGj03kSJk5//TjaYe2ZVa66J37BiQOq78CnHcC78av329sVSB208tMnRqXj3UhLJY50oV3BfYYNWLMO5q15V2qHuNiYXDOseE5Ge1Mr7dJ7RqhdZJMcWkYith5meopmrZOugfdjvkAFq8DdS4eGhDs0r1UKwmiaeIbq+Qmx8nUWXA99i++plTIGIjelJ1BBKQX6TGMlY2yzG313mEg865KMJsIsNaih5guL6HYV0sxIRxpQV8F3u30DI3RqghkaJH8dqEHA+mIDcHxC6oaB6oBYA0EyfGkF08d6Apu/uNQcCi/2Mp1SlaE4ugl0PHGhLh1O7rbjGtXVGZYwSUvSB2wv7JxLp8lGYUJO+xlCfCVLZBm3jzWQWwENmga/w6t1Wx1rwOfjUxr+A7SRjqp8tOWJFHyRWBmLpeIXvKL1gBp9A27ihu43pdtJHr9ODhIjwuY7RxER3yyhmbnOYZNLMNkR/V1PgeqPR0nRblZAKQcIyRxbY0ry0PTukyTw+KpWCIduAljBEfv83bza5x5ky7j61gOblVahtYf4C4hg75LVRV5wH0FytstwXWAW6VtbZfycV6U71UcrhR77CEVOk/SZiRwbR8cnhFDpOmoo2eUYyrpqYVA1pbkveRCJ4ewd76JUJseaXcpShOu+nynuwDEyQH0zx33l3CLtFJr20IswHIkJZg8VfC0QMo91CmhuA2zYuzpvY1UN+XJlt+v4HbuzBvWfX8ISTG3DAlLRxLftQKX82CIp8eCkgnCCeZfoOibO1yUyCmryPbATXx6BOu9VYLRuFKdF54XsY5SNDwr+o01CFpEWwI4I9CxVslkeKIdldF5Zo9SO9cs2soKtOCKwBw8aJxCtkDs/W7jg+bhzGfZMU1ijYeANp8p7Q1VFfYohijWScFECoyQrbbFGjUHaJqmaZqmaZqmaZqmWZp0ZdaZ/+6JzF+Pdv8qwvP7/11OzX5rv7Xf2m/t//jt/z8AvHS+UQB6AAA=';

function decodeB64(b64: string): Uint8Array {
  return new Uint8Array(Buffer.from(b64, 'base64'));
}

describe('untarGzip hardening and tar-bomb abort', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('aborts gzip tar bomb before decompressing and buffering past maxDecompressedBytes', async () => {
    const big = new Uint8Array(4 * 1024 * 1024); // 4 MiB decompressed single gzip member
    for (let i = 0; i < big.length; i++) big[i] = (i * 31) & 0x0f;
    const compressed = new Uint8Array(gzipSync(big));
    const chunkSize = Math.max(64, Math.ceil(compressed.length / 40));
    const totalChunks = Math.ceil(compressed.length / chunkSize);
    let pulls = 0;
    let cancelled = false;
    const stream = new ReadableStream<Uint8Array>({
      async pull(ctrl) {
        if (pulls >= totalChunks || cancelled) {
          ctrl.close();
          return;
        }
        await new Promise((r) => setTimeout(r, 1));
        if (cancelled) return;
        const start = pulls * chunkSize;
        pulls++;
        ctrl.enqueue(compressed.subarray(start, Math.min(compressed.length, start + chunkSize)));
      },
      cancel() {
        cancelled = true;
      },
    });

    await expect(untarGzip(stream, { maxDecompressedBytes: 64 * 1024 })).rejects.toMatchObject({
      code: 'bundle_invalid',
    });
    expect(pulls).toBeLessThan(totalChunks);

    const rep = await verifyBundle(compressed, { maxDecompressedBytes: 64 * 1024 });
    expect(rep.result).toBe('invalid');
    expect(rep.failures[0]?.code).toBe('bundle_invalid');
  });

  it('rejects path traversal, symlinks, hardlinks, duplicates, bad checksums, and non-gzip bytes', async () => {
    const cases: [string, Uint8Array][] = [
      ['dotdot name', buildTarGzip([{ name: '../evil', data: 'x' }])],
      ['dotdot prefix', buildTarGzip([{ name: 'evil', prefix: 'sub/..', data: 'x' }])],
      ['PAX path traversal', buildTarGzip([{ name: 'README.txt', paxPath: '../evil', data: 'x' }])],
      ['PAX global path traversal', buildTarGzip([{ name: 'README.txt', paxGlobalPath: '../evil', data: 'x' }])],
      ['GNU longname path traversal', buildTarGzip([{ name: 'README.txt', gnuLongName: '../evil', data: 'x' }])],
      ['leading slash', buildTarGzip([{ name: '/etc/passwd', data: 'x' }])],
      ['backslash', buildTarGzip([{ name: 'a\\b', data: 'x' }])],
      ['symlink', buildTarGzip([{ name: 'keys.json', typeflag: '2', linkname: 'README.txt', data: '' }])],
      ['hardlink', buildTarGzip([{ name: 'keys.json', typeflag: '1', linkname: 'README.txt', data: '' }])],
      ['directory', buildTarGzip([{ name: 'dir', typeflag: '5', data: '' }])],
      ['regular with linkname', buildTarGzip([{ name: 'README.txt', typeflag: '0', linkname: 'other', data: 'x' }])],
      [
        'duplicate entry',
        buildTarGzip([
          { name: 'README.txt', data: 'a' },
          { name: 'README.txt', data: 'b' },
        ]),
      ],
      ['bad checksum', buildTarGzip([{ name: 'README.txt', data: 'ok', corruptChecksum: true }])],
      ['not gzip', te.encode('not a tar gz bundle')],
    ];

    for (const [label, gz] of cases) {
      await expect(untarGzip(gz), label).rejects.toMatchObject({ code: 'bundle_invalid' });
    }
  });
});

describe('verifyBundle across release bundles, v2 dual-sealed bundles, and tamper vectors', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('verifies every release bundle in testdata/release-bundles offline with 0 network calls', async () => {
    const fetchSpy = vi.fn(() => {
      throw new Error('network forbidden during offline bundle verification');
    });
    vi.stubGlobal('fetch', fetchSpy);

    const versions = readdirSync(repo('testdata/release-bundles'), { withFileTypes: true })
      .filter((d) => d.isDirectory())
      .map((d) => d.name)
      .sort();
    expect(versions.length).toBeGreaterThanOrEqual(15);

    for (const v of versions) {
      const keys = await parseKeySet(readBytes(`testdata/release-bundles/${v}/keys.json`));
      const gz = readBytes(`testdata/release-bundles/${v}/bundle.tar.gz`);
      const rep = await verifyBundle(gz, {
        keys,
        strict: true,
        keysPinned: true,
        input: `bundle-${v}.tar.gz`,
      });
      expect(rep.result, `${v} failures: ${JSON.stringify(rep.failures)}`).toBe('valid');
      expect(rep.bundle?.manifest).toBe('ok');
      expect(rep.bundle?.manifest_seal).toBe('ok');
      expect(rep.bundle?.sealed_by).toBeTruthy();
      expect(rep.failures).toHaveLength(0);

      // Bundle's own keys (unpinned) also verify cleanly with keys_not_pinned warning.
      const unpinned = await verifyBundle(gz);
      expect(unpinned.result).toBe('valid');
      expect(unpinned.warnings.some((w) => w.code === 'keys_not_pinned')).toBe(true);
    }
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it('verifies stamped.tar.gz (bundle with timestamps.json)', async () => {
    const gz = readBytes('testdata/timestamps/stamped.tar.gz');
    const rep = await verifyBundle(gz, { input: 'stamped.tar.gz' });
    expect(rep.result).toBe('valid');
    expect(rep.deeds).toBe(20);
    expect(rep.intact).toBe(20);
    expect(rep.bundle?.files).toBe(6);
    expect(rep.bundle?.manifest).toBe('ok');
    expect(rep.bundle?.manifest_seal).toBe('ok');
  });

  it('verifies a v2 dual-sealed (Ed25519 + ML-DSA-65) bundle and rejects tampered/downgraded seals', async () => {
    const v2Keys = await parseKeySet(readBytes('testdata/deeds/v2/keys.json'));
    const gz = decodeB64(V2_DUAL_BUNDLE_B64);
    const rep = await verifyBundle(gz, { keys: v2Keys, strict: true, keysPinned: true, input: 'v2-dual.tar.gz' });
    expect(rep.result, JSON.stringify(rep.failures)).toBe('valid');
    expect(rep.deeds).toBe(2);
    expect(rep.bundle?.manifest).toBe('ok');
    expect(rep.bundle?.manifest_seal).toBe('ok');
    expect(rep.bundle?.sealed_by_keys).toHaveLength(2);

    // Tamper 1 byte in manifest.seal.json ML-DSA-65 signature.
    const entries = cloneEntries(gz);
    const sealIdx = entries.findIndex((e) => e.name === 'manifest.seal.json');
    expect(sealIdx).toBeGreaterThan(0);
    const sealObj = JSON.parse(new TextDecoder().decode(entries[sealIdx]!.data));
    const sigChars = sealObj.seals[1].seal.split('');
    sigChars[20] = sigChars[20] === 'A' ? 'B' : 'A';
    sealObj.seals[1].seal = sigChars.join('');
    entries[sealIdx]!.data = te.encode(JSON.stringify(sealObj));
    const badSealRep = await verifyBundle(buildTarGzip(entries), { keys: v2Keys });
    expect(badSealRep.result).toBe('invalid');
    expect(badSealRep.failures[0]?.code).toBe('bundle_seal_invalid');

    // Oversize manifest.seal.json (> 16 KiB) must be rejected cleanly with bundle_invalid.
    entries[sealIdx]!.data = new Uint8Array(16385).fill(0x20);
    const bigSealRep = await verifyBundle(buildTarGzip(entries), { keys: v2Keys });
    expect(bigSealRep.result).toBe('invalid');
    expect(bigSealRep.failures[0]?.code).toBe('bundle_invalid');
  });

  it('rejects post-quantum anti-downgrade when active ML-DSA-65 key exists at created_at on v1 seal', async () => {
    const v1Gz = readBytes('testdata/release-bundles/0.16.0/bundle.tar.gz');
    const entries = cloneEntries(v1Gz);
    const mf = JSON.parse(new TextDecoder().decode(entries.find((e) => e.name === 'manifest.json')!.data));
    const baseKeys = JSON.parse(readText('testdata/release-bundles/0.16.0/keys.json'));
    const v2KeysRaw = JSON.parse(readText('testdata/deeds/v2/keys.json'));
    const qKey = v2KeysRaw.keys.find((k: { alg: string }) => k.alg === 'ML-DSA-65');
    // Activate qKey strictly after last deed (range.to) and at/before manifest.created_at, so deeds pass
    // while verifyBundleSeal rejects the v1-only manifest seal under anti-downgrade.
    const afterDeeds = new Date(Date.parse(mf.range.to) + 1).toISOString();
    expect(Date.parse(afterDeeds)).toBeLessThanOrEqual(Date.parse(mf.created_at));
    const downgradedKeys = await parseKeySet(
      te.encode(JSON.stringify({ ...baseKeys, keys: [...baseKeys.keys, { ...qKey, activated_at: afterDeeds }] })),
    );
    const rep = await verifyBundle(v1Gz, { keys: downgradedKeys, keysPinned: true });
    expect(rep.result, JSON.stringify(rep.failures)).toBe('invalid');
    expect(rep.failures[0]?.code).toBe('bundle_seal_invalid');
  });
});

describe('browser UI bundle support', () => {
  it('accepts .tar.gz / .tgz in index.html and removes unsupported stub in ui/main.ts', () => {
    const html = readText('web/verify/index.html');
    const ui = readText('web/verify/src/ui/main.ts');
    expect(html).toContain('.tar.gz');
    expect(html).toContain('.tgz');
    expect(ui).toContain('verifyBundle');
    expect(ui).not.toContain('innerHTML');
    expect(ui).not.toContain('Bundles (.tar.gz) are checked by the CLI for now');
  });
});
