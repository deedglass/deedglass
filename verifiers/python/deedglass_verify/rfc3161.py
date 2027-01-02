"""Standalone RFC 3161 time-stamp token & X.509 chain verification (zero external dependencies)."""

from __future__ import annotations

import base64
import datetime
import hashlib
import hmac
import re
from dataclasses import dataclass
from typing import Any

from . import ed25519
from .canon import jcs, parse_strict, StrictError
from .der import (
    DERError,
    TLV,
    children,
    is_ctx,
    parse_bitstring,
    parse_bool,
    parse_int,
    parse_octets,
    parse_oid,
    parse_one,
    parse_time,
    seq,
    set_of,
)
from .errors import VerifyError
from .keys import b64url_decode, valid_time

MAX_TOKEN_BYTES = 64 * 1024
MAX_BUNDLE_TIMESTAMPS = 1024 * 1024
MAX_HEADS = 100_000
MAX_TOKENS = 8
MAX_SERVICES = 4
MAX_URL_LEN = 512
MAX_COSE_BYTES = 64 * 1024

OID_SIGNED_DATA = "1.2.840.113549.1.7.2"
OID_TST_INFO = "1.2.840.113549.1.9.16.1.4"
OID_ATTR_CONTENT_TYPE = "1.2.840.113549.1.9.3"
OID_ATTR_DIGEST = "1.2.840.113549.1.9.4"
OID_ATTR_SIGNING_V1 = "1.2.840.113549.1.9.16.2.12"
OID_ATTR_SIGNING_V2 = "1.2.840.113549.1.9.16.2.47"

OID_SHA1 = "1.3.14.3.2.26"
OID_SHA256 = "2.16.840.1.101.3.4.2.1"
OID_SHA384 = "2.16.840.1.101.3.4.2.2"
OID_SHA512 = "2.16.840.1.101.3.4.2.3"

OID_RSA = "1.2.840.113549.1.1.1"
OID_RSA_SHA256 = "1.2.840.113549.1.1.11"
OID_RSA_SHA384 = "1.2.840.113549.1.1.12"
OID_RSA_SHA512 = "1.2.840.113549.1.1.13"

OID_EC_PUB = "1.2.840.10045.2.1"
OID_ECDSA_SHA256 = "1.2.840.10045.4.3.2"
OID_ECDSA_SHA384 = "1.2.840.10045.4.3.3"
OID_ECDSA_SHA512 = "1.2.840.10045.4.3.4"
OID_ED25519 = "1.3.101.112"

OID_P256 = "1.2.840.10045.3.1.7"
OID_P384 = "1.3.132.0.34"
OID_P521 = "1.3.132.0.35"

OID_EXT_KEY_USAGE = "2.5.29.37"
OID_BASIC_CONSTRAINTS = "2.5.29.19"
OID_KEY_USAGE = "2.5.29.15"
OID_SUBJECT_KEY_ID = "2.5.29.14"
OID_TIME_STAMPING = "1.3.6.1.5.5.7.3.8"

_PKCS1_PREFIX = {
    "sha256": bytes.fromhex("3031300d060960864801650304020105000420"),
    "sha384": bytes.fromhex("3041300d060960864801650304020205000430"),
    "sha512": bytes.fromhex("3051300d060960864801650304020305000440"),
}

_CURVES: dict[str, tuple[int, int, int, int, int, int, int]] = {
    OID_P256: (
        32,
        0xFFFFFFFF00000001000000000000000000000000FFFFFFFFFFFFFFFFFFFFFFFF,
        0x5AC635D8AA3A93E7B3EBBD55769886BC651D06B0CC53B0F63BCE3C3E27D2604B,
        0xFFFFFFFF00000000FFFFFFFFFFFFFFFFBCE6FAADA7179E84F3B9CAC2FC632551,
        0x6B17D1F2E12C4247F8BCE6E563A440F277037D812DEB33A0F4A13945D898C296,
        0x4FE342E2FE1A7F9B8EE7EB4A7C0F9E162BCE33576B315ECECBB6406837BF51F5,
        256,
    ),
    OID_P384: (
        48,
        0xFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFEFFFFFFFF0000000000000000FFFFFFFF,
        0xB3312FA7E23EE7E4988E056BE3F82D19181D9C6EFE8141120314088F5013875AC656398D8A2ED19D2A85C8EDD3EC2AEF,
        0xFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFC7634D81F4372DDF581A0DB248B0A77AECEC196ACCC52973,
        0xAA87CA22BE8B05378EB1C71EF320AD746E1D3B628BA79B9859F741E082542A385502F25DBF55296C3A545E3872760AB7,
        0x3617DE4A96262C6F5D9E98BF9292DC29F8F41DBD289A147CE9DA3113B5F0B8C00A60B1CE1D7E819D7A431D7C90EA0E5F,
        384,
    ),
    OID_P521: (
        66,
        (1 << 521) - 1,
        0x0051953EB9618E1C9A1F929A21A0B68540EEA2DA725B99B315F3B8B489918EF109E156193951EC7E937B1652C0BD3BB1BF073573DF883D2C34F1EF451FD46B503F00,
        0x01FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFA51868783BF2F966B7FCC0148F709A5D03BB5C9B8899C47AEBB6FB71E91386409,
        0x00C6858E06B70404E9CD9E3ECB662395B4429C648139053FB521F828AF606B4D3DBAA14B5E77EFE75928FE1DC127A2FFA8DE3348B3C1856A429BF97E7E31C2E5BD66,
        0x011839296A789A3BC0045C8A5FB42C7D1BD998F54449579B446817AFBD17273E662C97EE72995EF42640C550B9013FAD0761353C7086A272C24088BE94769FD16650,
        521,
    ),
}

_ORG_RE = re.compile(r"^org_[0-7][0-9a-hjkmnp-tv-z]{25}$")
_DEED_RE = re.compile(r"^deed_[0-7][0-9a-hjkmnp-tv-z]{25}$")
_HASH_RE = re.compile(r"^sha256:[0-9a-f]{64}$")
_URL_RE = re.compile(r"^https?://[^@\s]+$")
_B64_COORD = re.compile(r"^[A-Za-z0-9_-]{43}$")


def _ec_add(p1: tuple[int, int] | None, p2: tuple[int, int] | None, p: int, a: int) -> tuple[int, int] | None:
    if p1 is None:
        return p2
    if p2 is None:
        return p1
    x1, y1 = p1
    x2, y2 = p2
    if x1 == x2:
        if (y1 + y2) % p == 0:
            return None
        lam = ((3 * x1 * x1 + a) * pow((2 * y1) % p, -1, p)) % p
    else:
        lam = ((y2 - y1) * pow((x2 - x1) % p, -1, p)) % p
    x3 = (lam * lam - x1 - x2) % p
    y3 = (lam * (x1 - x3) - y1) % p
    return x3, y3


def _ec_mul(k: int, pt: tuple[int, int], p: int, a: int) -> tuple[int, int] | None:
    res: tuple[int, int] | None = None
    addend: tuple[int, int] | None = pt
    while k:
        if k & 1:
            res = _ec_add(res, addend, p, a)
        addend = _ec_add(addend, addend, p, a)
        k >>= 1
    return res


def _hash_digest(name: str, msg: bytes) -> bytes:
    return {"sha256": hashlib.sha256, "sha384": hashlib.sha384, "sha512": hashlib.sha512}[name](msg).digest()


def _verify_sig(alg_oid: str, spki_alg: str, spki_param: str | None, spki_key: bytes, digest_alg: str | None, msg: bytes, sig: bytes) -> bool:
    if alg_oid == OID_ED25519 or spki_alg == OID_ED25519:
        if spki_alg != OID_ED25519 or len(spki_key) != 32 or len(sig) != 64:
            return False
        if digest_alg is not None and digest_alg not in ("sha256", "sha384", "sha512"):
            return False
        return ed25519.verify(spki_key, msg, sig)

    # RSA PKCS#1 v1.5
    rsa_hash = {OID_RSA_SHA256: "sha256", OID_RSA_SHA384: "sha384", OID_RSA_SHA512: "sha512"}.get(alg_oid)
    if alg_oid == OID_RSA:
        rsa_hash = digest_alg
    if rsa_hash is not None:
        if spki_alg != OID_RSA or (digest_alg is not None and rsa_hash != digest_alg):
            return False
        try:
            kseq = seq(parse_one(spki_key))
            if len(kseq) != 2:
                return False
            n = parse_int(kseq[0])
            e = parse_int(kseq[1])
        except DERError:
            return False
        if n <= 0 or n.bit_length() < 1024 or e < 3 or e % 2 == 0:
            return False
        k = (n.bit_length() + 7) // 8
        if len(sig) != k:
            return False
        s_int = int.from_bytes(sig, "big")
        if s_int >= n:
            return False
        em = pow(s_int, e, n).to_bytes(k, "big")
        t = _PKCS1_PREFIX[rsa_hash] + _hash_digest(rsa_hash, msg)
        if k < len(t) + 11:
            return False
        ps = b"\xff" * (k - len(t) - 3)
        want = b"\x00\x01" + ps + b"\x00" + t
        return hmac.compare_digest(em, want)

    # ECDSA
    ec_hash = {OID_ECDSA_SHA256: "sha256", OID_ECDSA_SHA384: "sha384", OID_ECDSA_SHA512: "sha512"}.get(alg_oid)
    if alg_oid == OID_EC_PUB:
        ec_hash = digest_alg
    if ec_hash is not None:
        if spki_alg != OID_EC_PUB or spki_param not in _CURVES or (digest_alg is not None and ec_hash != digest_alg):
            return False
        coord_len, p, b_coef, order, gx, gy, nbits = _CURVES[spki_param]
        if len(spki_key) != 1 + 2 * coord_len or spki_key[0] != 0x04:
            return False
        qx = int.from_bytes(spki_key[1 : 1 + coord_len], "big")
        qy = int.from_bytes(spki_key[1 + coord_len :], "big")
        a_coef = p - 3
        if qx >= p or qy >= p or (qy * qy - (qx * qx * qx + a_coef * qx + b_coef)) % p != 0:
            return False
        try:
            s_els = seq(parse_one(sig))
            if len(s_els) != 2:
                return False
            r = parse_int(s_els[0])
            s = parse_int(s_els[1])
        except DERError:
            return False
        if not (1 <= r < order and 1 <= s < order):
            return False
        dg = _hash_digest(ec_hash, msg)
        z = int.from_bytes(dg, "big")
        if len(dg) * 8 > nbits:
            z >>= len(dg) * 8 - nbits
        w = pow(s, -1, order)
        u1 = (z * w) % order
        u2 = (r * w) % order
        pt = _ec_add(_ec_mul(u1, (gx, gy), p, a_coef), _ec_mul(u2, (qx, qy), p, a_coef), p, a_coef)
        return pt is not None and (pt[0] % order) == r

    return False


@dataclass(frozen=True)
class Cert:
    raw: bytes
    tbs_raw: bytes
    serial: int
    issuer_raw: bytes
    subject_raw: bytes
    not_before: datetime.datetime
    not_after: datetime.datetime
    sig_alg: str
    sig_bytes: bytes
    spki_alg: str
    spki_param: str | None
    spki_key: bytes
    is_ca: bool
    ekus: tuple[str, ...]
    ski: bytes | None
    key_cert_sign: bool


def _parse_alg_id(tlv: TLV) -> tuple[str, str | None]:
    els = seq(tlv)
    if not els or len(els) > 2:
        raise DERError("invalid AlgorithmIdentifier")
    oid = parse_oid(els[0])
    param_oid = parse_oid(els[1]) if len(els) == 2 and els[1].tag == 0x06 else None
    return oid, param_oid


def parse_cert(raw: bytes) -> Cert:
    top = seq(parse_one(raw))
    if len(top) != 3:
        raise DERError("Cert must have 3 elements")
    tbs_tlv, sa_tlv, sig_tlv = top
    tbs = seq(tbs_tlv)
    idx = 0
    if tbs and is_ctx(tbs[0], 0, True):
        ver_els = children(tbs[0])
        if len(ver_els) != 1:
            raise DERError("invalid Cert version")
        _ = parse_int(ver_els[0])
        idx = 1
    if len(tbs) < idx + 6:
        raise DERError("truncated TBSCertificate")
    serial = parse_int(tbs[idx])
    _, _ = _parse_alg_id(tbs[idx + 1])
    issuer_raw = tbs[idx + 2].raw
    val = seq(tbs[idx + 3])
    if len(val) != 2:
        raise DERError("invalid Validity")
    nb = parse_time(val[0])
    na = parse_time(val[1])
    subject_raw = tbs[idx + 4].raw
    spki = seq(tbs[idx + 5])
    if len(spki) != 2:
        raise DERError("invalid SubjectPublicKeyInfo")
    spki_alg, spki_param = _parse_alg_id(spki[0])
    spki_key = parse_bitstring(spki[1])

    is_ca = False
    ekus: list[str] = []
    ski: bytes | None = None
    key_cert_sign = True  # absent KeyUsage imposes no KU restriction unless present
    for ext_field in tbs[idx + 6 :]:
        if is_ctx(ext_field, 3, True):
            wrappers = children(ext_field)
            if len(wrappers) != 1:
                raise DERError("invalid extensions wrapper")
            for ext in seq(wrappers[0]):
                e_els = seq(ext)
                if len(e_els) not in (2, 3):
                    raise DERError("invalid Extension")
                e_oid = parse_oid(e_els[0])
                oct_tlv = e_els[-1]
                if len(e_els) == 3:
                    _ = parse_bool(e_els[1])
                ext_val = parse_octets(oct_tlv)
                if e_oid == OID_BASIC_CONSTRAINTS:
                    bc = seq(parse_one(ext_val))
                    if bc and bc[0].tag == 0x01:
                        is_ca = parse_bool(bc[0])
                elif e_oid == OID_EXT_KEY_USAGE:
                    for u in seq(parse_one(ext_val)):
                        ekus.append(parse_oid(u))
                elif e_oid == OID_SUBJECT_KEY_ID:
                    ski = parse_octets(parse_one(ext_val))
                elif e_oid == OID_KEY_USAGE:
                    ku = parse_bitstring(parse_one(ext_val))
                    key_cert_sign = bool(ku and (ku[0] & 0x04))  # keyCertSign is bit 5 (MSB=bit 0 -> mask 0x04)

    sig_alg, _ = _parse_alg_id(sa_tlv)
    sig_bytes = parse_bitstring(sig_tlv)
    return Cert(
        raw=raw,
        tbs_raw=tbs_tlv.raw,
        serial=serial,
        issuer_raw=issuer_raw,
        subject_raw=subject_raw,
        not_before=nb,
        not_after=na,
        sig_alg=sig_alg,
        sig_bytes=sig_bytes,
        spki_alg=spki_alg,
        spki_param=spki_param,
        spki_key=spki_key,
        is_ca=is_ca,
        ekus=tuple(ekus),
        ski=ski,
        key_cert_sign=key_cert_sign,
    )


def parse_pem_roots(pem: bytes) -> list[Cert]:
    text = pem.decode("utf-8")
    lbl = "CERT" "IFICATE"
    blocks = re.findall(rf"-----BEGIN {lbl}-----\s*([A-Za-z0-9+/=\s]+?)\s*-----END {lbl}-----", text)
    if not blocks:
        raise ValueError("no PEM certs found")
    roots: list[Cert] = []
    for blk in blocks:
        der = base64.b64decode("".join(blk.split()), validate=True)
        roots.append(parse_cert(der))
    return roots


def _digest_name(oid: str) -> str | None:
    return {OID_SHA256: "sha256", OID_SHA384: "sha384", OID_SHA512: "sha512"}.get(oid)


def _check_chain(signer: Cert, intermediates: list[Cert], roots: list[Cert], at: datetime.datetime, depth: int = 0) -> bool:
    if depth > 8:
        return False
    if not (signer.not_before <= at <= signer.not_after):
        return False
    for r in roots:
        if signer.raw == r.raw:
            return True
        if signer.issuer_raw == r.subject_raw and r.is_ca and r.key_cert_sign and (r.not_before <= at <= r.not_after):
            if _verify_sig(signer.sig_alg, r.spki_alg, r.spki_param, r.spki_key, None, signer.tbs_raw, signer.sig_bytes):
                return True
    for inter in intermediates:
        if inter.raw != signer.raw and signer.issuer_raw == inter.subject_raw and inter.is_ca and inter.key_cert_sign:
            if _verify_sig(signer.sig_alg, inter.spki_alg, inter.spki_param, inter.spki_key, None, signer.tbs_raw, signer.sig_bytes):
                if _check_chain(inter, intermediates, roots, at, depth + 1):
                    return True
    return False


def verify_token(der: bytes, imprint: bytes, roots: list[Cert] | None = None) -> tuple[datetime.datetime, bool]:
    """Verifies a DER RFC 3161 ContentInfo token over SHA-256 imprint. Returns (genTime_utc, pinned)."""
    if len(der) > MAX_TOKEN_BYTES:
        raise ValueError("the token is larger than 64 KiB")
    try:
        ci = seq(parse_one(der))
    except DERError as e:
        raise ValueError(f"malformed DER ({e})") from e
    if len(ci) != 2 or parse_oid(ci[0]) != OID_SIGNED_DATA or not is_ctx(ci[1], 0, True):
        raise ValueError("not CMS SignedData")
    sd_els = children(ci[1])
    if len(sd_els) != 1:
        raise ValueError("invalid SignedData wrapper")
    sd = seq(sd_els[0])
    if len(sd) < 4:
        raise ValueError("truncated SignedData")
    eci = seq(sd[2])
    if len(eci) != 2 or parse_oid(eci[0]) != OID_TST_INFO or not is_ctx(eci[1], 0, True):
        raise ValueError("encapsulated content is not TSTInfo")
    ec_els = children(eci[1])
    if len(ec_els) != 1:
        raise ValueError("invalid TSTInfo octets")
    tst_bytes = parse_octets(ec_els[0])

    # Extract embedded certificates (optional [0] IMPLICIT CertificateSet).
    certs: list[Cert] = []
    rest = sd[3:]
    if rest and is_ctx(rest[0], 0, True):
        for c_tlv in children(rest[0]):
            certs.append(parse_cert(c_tlv.raw))
        rest = rest[1:]
    if rest and is_ctx(rest[0], 1, True):
        rest = rest[1:]
    if len(rest) != 1:
        raise ValueError("missing SignerInfos")
    sis = set_of(rest[0])
    if len(sis) != 1:
        raise ValueError("expected exactly one SignerInfo")
    si = seq(sis[0])
    if len(si) < 6:
        raise ValueError("truncated SignerInfo")
    _ = parse_int(si[0])
    sid = si[1]
    digest_oid, _ = _parse_alg_id(si[2])
    dname = _digest_name(digest_oid)
    if dname is None:
        raise ValueError("unsupported digest algorithm")
    if not is_ctx(si[3], 0, True):
        raise ValueError("signed attributes are required")
    signed_attrs_bytes = b"\x31" + si[3].raw[1:]
    attr_tlvs = children(si[3])
    sig_alg_oid, _ = _parse_alg_id(si[4])
    sig_bytes = parse_octets(si[5])

    # Parse TSTInfo.
    tst = seq(parse_one(tst_bytes))
    if len(tst) < 5 or parse_int(tst[0]) != 1:
        raise ValueError("invalid TSTInfo")
    _ = parse_oid(tst[1])
    mi = seq(tst[2])
    if len(mi) != 2:
        raise ValueError("invalid messageImprint")
    mi_alg, _ = _parse_alg_id(mi[0])
    mi_hash = parse_octets(mi[1])
    if mi_alg != OID_SHA256 or not hmac.compare_digest(mi_hash, imprint):
        raise ValueError("message imprint does not match head")
    _ = parse_int(tst[3])
    gen_time = parse_time(tst[4])

    # Match signer cert by IssuerAndSerialNumber or [0] SubjectKeyIdentifier.
    signer: Cert | None = None
    if is_ctx(sid, 0, False):
        for c in certs:
            if c.ski is not None and c.ski == sid.content:
                signer = c
                break
    else:
        sid_els = seq(sid)
        if len(sid_els) != 2:
            raise ValueError("invalid SignerIdentifier")
        issuer_raw = sid_els[0].raw
        serial = parse_int(sid_els[1])
        for c in certs:
            if c.issuer_raw == issuer_raw and c.serial == serial:
                signer = c
                break
    if signer is None:
        raise ValueError("signer cert missing from token")

    # Verify signedAttrs: contentType, messageDigest, ESS signingCertificate(v1/v2).
    got_type = got_digest = got_ess = False
    want_tst_digest = _hash_digest(dname, tst_bytes)
    for a_tlv in attr_tlvs:
        a_els = seq(a_tlv)
        if len(a_els) != 2:
            raise ValueError("invalid Attribute")
        a_oid = parse_oid(a_els[0])
        vals = set_of(a_els[1])
        if len(vals) != 1:
            raise ValueError("Attribute must have 1 value")
        v = vals[0]
        if a_oid == OID_ATTR_CONTENT_TYPE:
            if parse_oid(v) != OID_TST_INFO:
                raise ValueError("contentType is not TSTInfo")
            got_type = True
        elif a_oid == OID_ATTR_DIGEST:
            if not hmac.compare_digest(parse_octets(v), want_tst_digest):
                raise ValueError("signed messageDigest mismatch")
            got_digest = True
        elif a_oid in (OID_ATTR_SIGNING_V1, OID_ATTR_SIGNING_V2):
            v2 = a_oid == OID_ATTR_SIGNING_V2
            sc = seq(v)
            if not sc:
                raise ValueError("empty SigningCertificate")
            ids = seq(sc[0])
            if not ids:
                raise ValueError("empty certs in SigningCertificate")
            cert_id = seq(ids[0])
            if not cert_id:
                raise ValueError("empty ESSCertID")
            ess_alg = "sha256" if v2 else "sha1"
            idx_hash = 0
            if v2 and cert_id[0].tag == 0x30:
                ess_oid, _ = _parse_alg_id(cert_id[0])
                ess_alg = _digest_name(ess_oid) or ""
                if not ess_alg:
                    raise ValueError("unsupported ESSCertIDv2 hash")
                idx_hash = 1
            if idx_hash >= len(cert_id):
                raise ValueError("missing ESS certHash")
            ess_hash = parse_octets(cert_id[idx_hash])
            got_cert_hash = hashlib.sha1(signer.raw).digest() if ess_alg == "sha1" else _hash_digest(ess_alg, signer.raw)
            if not hmac.compare_digest(got_cert_hash, ess_hash):
                raise ValueError("ESS signing-cert hash mismatch")
            got_ess = True

    if not (got_type and got_digest and got_ess):
        raise ValueError("missing required RFC 3161 signed attribute")

    # Verify SignerInfo cryptographic signature, signer TimeStamping EKU, and validity at genTime.
    if not _verify_sig(sig_alg_oid, signer.spki_alg, signer.spki_param, signer.spki_key, dname, signed_attrs_bytes, sig_bytes):
        raise ValueError("TSA signature does not verify")
    if OID_TIME_STAMPING not in signer.ekus:
        raise ValueError("signer cert lacks TimeStamping extended key usage")
    if not (signer.not_before <= gen_time <= signer.not_after):
        raise ValueError("genTime outside TSA signer cert validity")

    pinned = False
    if roots is not None:
        if not _check_chain(signer, certs, roots, gen_time):
            raise ValueError("TSA cert does not chain to --tsa-roots at genTime")
        pinned = True
    return gen_time, pinned


def parse_timestamps_file(raw: bytes, limit: int, in_bundle: bool = False) -> dict[str, Any]:
    def bad(detail: str) -> VerifyError:
        if in_bundle:
            return VerifyError("bundle_invalid", detail=f"This bundle's timestamps.json is not valid ({detail}).")
        return VerifyError("timestamp_invalid", seq=None, detail=detail)

    if len(raw) > limit:
        raise bad("too large")
    try:
        doc = parse_strict(raw)
    except StrictError as e:
        raise bad(str(e)) from e
    if jcs(doc) != raw or not isinstance(doc, dict):
        raise bad("not canonical JSON")
    if set(doc.keys()) != {"object", "v", "org", "heads"}:
        raise bad("unexpected top-level fields")
    if doc["object"] != "head_timestamps" or doc["v"] != 1 or not isinstance(doc["org"], str) or not _ORG_RE.fullmatch(doc["org"]):
        raise bad("invalid header fields")
    heads = doc["heads"]
    if not isinstance(heads, list) or len(heads) > MAX_HEADS:
        raise bad("invalid heads")
    prev_seq = 0
    for entry in heads:
        if not isinstance(entry, dict) or set(entry.keys()) != {"head", "rfc3161", "scitt"}:
            raise bad("invalid entry")
        h = entry["head"]
        if not isinstance(h, dict) or set(h.keys()) != {"object", "v", "org", "seq", "deed_id", "body_hash", "issued_at"}:
            raise bad("invalid head")
        if h["object"] != "chain_head" or h["v"] != 1 or h["org"] != doc["org"]:
            raise bad("invalid head metadata")
        seq_no = h["seq"]
        if not isinstance(seq_no, int) or isinstance(seq_no, bool) or seq_no < 1 or seq_no <= prev_seq:
            raise bad("non-ascending head seq")
        prev_seq = seq_no
        if not _DEED_RE.fullmatch(str(h["deed_id"])) or not _HASH_RE.fullmatch(str(h["body_hash"])) or not valid_time(h["issued_at"]):
            raise bad("invalid head identifiers")
        rfc = entry["rfc3161"]
        scitt = entry["scitt"]
        if not isinstance(rfc, list) or not isinstance(scitt, list) or (not rfc and not scitt) or len(rfc) > MAX_TOKENS or len(scitt) > MAX_SERVICES:
            raise bad("invalid evidence arrays")
        for t in rfc:
            if not isinstance(t, dict) or set(t.keys()) != {"tsa", "token"} or not isinstance(t["tsa"], str) or not _URL_RE.fullmatch(t["tsa"]) or len(t["tsa"]) > MAX_URL_LEN:
                raise bad("invalid rfc3161 entry")
            tok = b64url_decode(t.get("token"))
            if tok is None or len(tok) > MAX_TOKEN_BYTES:
                raise bad("invalid token encoding")
        for r in scitt:
            if not isinstance(r, dict) or set(r.keys()) != {"service", "statement", "inclusion", "service_key"}:
                raise bad("invalid scitt entry")
    return doc


def _fmt_ts(dt: datetime.datetime) -> str:
    return dt.astimezone(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.") + f"{dt.microsecond // 1000:03d}Z"


def _fmt_human_ts(dt: datetime.datetime) -> str:
    return dt.astimezone(datetime.timezone.utc).strftime("%Y-%m-%d %H:%M:%S UTC")


def check_timestamps_docs(
    docs: list[dict[str, Any]],
    org: str | None,
    first_seq: int | None,
    last_seq: int | None,
    hashes: dict[int, str],
    tsa_roots: list[Cert] | None,
) -> tuple[list[dict[str, Any]], VerifyError | None, list[dict[str, str]]]:
    verified_heads: list[dict[str, Any]] = []
    warnings: list[dict[str, str]] = []
    unpin_tsa = False
    has_scitt = False
    before = 0

    for doc in docs:
        for entry in doc["heads"]:
            h = entry["head"]
            imprint = hashlib.sha256(jcs(h)).digest()
            evidence: list[dict[str, Any]] = []
            earliest: datetime.datetime | None = None
            for t in entry["rfc3161"]:
                raw_der = b64url_decode(t["token"])
                assert raw_der is not None
                try:
                    gen_time, pinned = verify_token(raw_der, imprint, tsa_roots)
                except (ValueError, DERError) as e:
                    return verified_heads, VerifyError("timestamp_invalid", seq=h["seq"], detail=f"the token from {t['tsa']}: {e}"), warnings
                unpin_tsa = unpin_tsa or not pinned
                if earliest is None or gen_time < earliest:
                    earliest = gen_time
                evidence.append({"kind": "rfc3161", "source": t["tsa"], "time": _fmt_ts(gen_time), "pinned": pinned})

            if entry["scitt"]:
                has_scitt = True
                for r in entry["scitt"]:
                    if earliest is None:
                        ts = datetime.datetime.strptime(h["issued_at"][:19], "%Y-%m-%dT%H:%M:%S").replace(tzinfo=datetime.timezone.utc)
                        earliest = ts
                    evidence.append({"kind": "scitt", "source": r["service"], "time": h["issued_at"], "pinned": False})

            when_iso = _fmt_ts(earliest) if earliest else h["issued_at"]
            when_human = _fmt_human_ts(earliest) if earliest else h["issued_at"]
            compared = "not_checked"
            if org is not None and last_seq is not None and first_seq is not None:
                if h["org"] != org:
                    return verified_heads, VerifyError("timestamp_invalid", seq=h["seq"], detail=f"head org {h['org']} != {org}"), warnings
                if h["seq"] > last_seq:
                    return verified_heads, VerifyError("chain_tail_missing", seq=h["seq"], last=last_seq, when=when_human), warnings
                if h["seq"] < first_seq:
                    before += 1
                    compared = "before_range"
                elif h["seq"] in hashes:
                    if hashes[h["seq"]] != h["body_hash"]:
                        return verified_heads, VerifyError("timestamp_mismatch", seq=h["seq"], when=when_human), warnings
                    compared = "matches"
            verified_heads.append({
                "seq": h["seq"],
                "body_hash": h["body_hash"],
                "at": when_iso,
                "compared": compared,
                "evidence": evidence,
            })

    if unpin_tsa:
        warnings.append({
            "code": "tsa_not_pinned",
            "message": "The TSA chains were checked against themselves, not against roots you trust.",
            "next": "Pass the TSAs' roots with --tsa-roots roots.pem to check who signed each timestamp.",
        })
    if has_scitt:
        warnings.append({
            "code": "service_not_pinned",
            "message": "The transparency service's registration was not checked against a service key (--scitt-key) in this standalone verifier.",
            "next": "Run deedglass verify --scitt-key key.jwk to verify RFC 9942 SCITT inclusion proofs.",
        })
    if before > 0:
        warnings.append({"code": "timestamp_before_range", "message": f"{before} timestamped head(s) fell before the earliest deed in range."})
    return verified_heads, None, warnings
