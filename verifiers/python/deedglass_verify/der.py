"""Strict canonical ASN.1 DER decoder (definite lengths, minimal integers/lengths/OIDs, no trailing bytes)."""

from __future__ import annotations

import datetime
import re
from dataclasses import dataclass

_UTC_TIME_RE = re.compile(rb"^(\d{2})(\d{2})(\d{2})(\d{2})(\d{2})(\d{2})Z$")
_GEN_TIME_RE = re.compile(rb"^(\d{4})(\d{2})(\d{2})(\d{2})(\d{2})(\d{2})(?:\.(\d+))?Z$")


class DERError(ValueError):
    """Malformed or non-canonical DER."""


@dataclass(frozen=True)
class TLV:
    tag: int
    raw: bytes
    content: bytes


def _read_tag(buf: memoryview, pos: int, end: int) -> tuple[int, int]:
    if pos >= end:
        raise DERError("unexpected EOF reading tag")
    tag = buf[pos]
    if (tag & 0x1F) == 0x1F:
        raise DERError("high-tag-number form disallowed in profile")
    return tag, pos + 1


def _read_length(buf: memoryview, pos: int, end: int) -> tuple[int, int]:
    if pos >= end:
        raise DERError("unexpected EOF reading length")
    b = buf[pos]
    pos += 1
    if b < 0x80:
        return b, pos
    if b == 0x80:
        raise DERError("indefinite length disallowed in DER")
    if b == 0xFF:
        raise DERError("reserved DER length byte 0xff")
    n = b & 0x7F
    if n > 4 or pos + n > end:
        raise DERError("invalid long-form DER length")
    if buf[pos] == 0:
        raise DERError("non-minimal DER long-form length (leading zero)")
    ln = int.from_bytes(buf[pos : pos + n], "big")
    if ln < 128:
        raise DERError("non-minimal DER long-form length (< 128)")
    return ln, pos + n


def read_tlv(buf: memoryview, pos: int, end: int) -> tuple[TLV, int]:
    start = pos
    tag, pos = _read_tag(buf, pos, end)
    ln, val_start = _read_length(buf, pos, end)
    val_end = val_start + ln
    if val_end > end:
        raise DERError("DER length overflows enclosing container")
    return TLV(tag=tag, raw=bytes(buf[start:val_end]), content=bytes(buf[val_start:val_end])), val_end


def parse_one(data: bytes) -> TLV:
    mv = memoryview(data)
    tlv, pos = read_tlv(mv, 0, len(mv))
    if pos != len(mv):
        raise DERError("trailing bytes after DER element")
    return tlv


def children(tlv: TLV, expected_tag: int | None = None) -> list[TLV]:
    if expected_tag is not None and tlv.tag != expected_tag:
        raise DERError(f"expected tag 0x{expected_tag:02x}, got 0x{tlv.tag:02x}")
    if (tlv.tag & 0x20) == 0:
        raise DERError("expected constructed DER tag")
    mv = memoryview(tlv.content)
    out: list[TLV] = []
    pos, end = 0, len(mv)
    while pos < end:
        child, pos = read_tlv(mv, pos, end)
        out.append(child)
    return out


def seq(tlv: TLV) -> list[TLV]:
    return children(tlv, 0x30)


def set_of(tlv: TLV) -> list[TLV]:
    return children(tlv, 0x31)


def is_ctx(tlv: TLV, num: int, constructed: bool | None = None) -> bool:
    if (tlv.tag & 0xC0) != 0x80 or (tlv.tag & 0x1F) != num:
        return False
    if constructed is not None and bool(tlv.tag & 0x20) != constructed:
        return False
    return True


def parse_int(tlv: TLV) -> int:
    if tlv.tag != 0x02 or len(tlv.content) == 0:
        raise DERError("invalid DER INTEGER")
    b = tlv.content
    if len(b) >= 2 and ((b[0] == 0x00 and (b[1] & 0x80) == 0) or (b[0] == 0xFF and (b[1] & 0x80) != 0)):
        raise DERError("non-minimal DER INTEGER")
    return int.from_bytes(b, "big", signed=True)


def parse_bool(tlv: TLV) -> bool:
    if tlv.tag != 0x01 or len(tlv.content) != 1:
        raise DERError("invalid DER BOOLEAN")
    b = tlv.content[0]
    if b == 0x00:
        return False
    if b == 0xFF:
        return True
    raise DERError("non-canonical DER BOOLEAN")


def parse_octets(tlv: TLV) -> bytes:
    if tlv.tag != 0x04:
        raise DERError("invalid DER OCTET STRING")
    return tlv.content


def parse_bitstring(tlv: TLV) -> bytes:
    if tlv.tag != 0x03 or len(tlv.content) < 1:
        raise DERError("invalid DER BIT STRING")
    unused = tlv.content[0]
    if unused > 7 or (len(tlv.content) == 1 and unused != 0):
        raise DERError("invalid DER BIT STRING unused bits")
    payload = tlv.content[1:]
    if unused and (payload[-1] & ((1 << unused) - 1)) != 0:
        raise DERError("non-zero unused bits in DER BIT STRING")
    return payload


def parse_oid(tlv: TLV) -> str:
    if tlv.tag != 0x06 or len(tlv.content) == 0:
        raise DERError("invalid DER OID")
    b = tlv.content
    first = b[0]
    if first < 40:
        arcs = [0, first]
    elif first < 80:
        arcs = [1, first - 40]
    else:
        arcs = [2, first - 80]
    i = 1
    while i < len(b):
        if b[i] == 0x80:
            raise DERError("non-minimal VLQ in OID")
        val = 0
        steps = 0
        while True:
            if i >= len(b) or steps >= 5:
                raise DERError("truncated or oversized OID arc")
            oct_ = b[i]
            i += 1
            steps += 1
            val = (val << 7) | (oct_ & 0x7F)
            if (oct_ & 0x80) == 0:
                break
        arcs.append(val)
    return ".".join(str(a) for a in arcs)


def parse_time(tlv: TLV) -> datetime.datetime:
    if tlv.tag == 0x17:
        m = _UTC_TIME_RE.fullmatch(tlv.content)
        if not m:
            raise DERError("invalid UTCTime")
        yy, mo, dd, hh, mm, ss = (int(g) for g in m.groups())
        yr = 2000 + yy if yy < 50 else 1900 + yy
        try:
            return datetime.datetime(yr, mo, dd, hh, mm, ss, tzinfo=datetime.timezone.utc)
        except ValueError as e:
            raise DERError("invalid UTCTime date") from e
    if tlv.tag == 0x18:
        m = _GEN_TIME_RE.fullmatch(tlv.content)
        if not m:
            raise DERError("invalid GeneralizedTime")
        yr, mo, dd, hh, mm, ss = (int(g) for g in m.groups()[:6])
        frac = m.group(7)
        if frac is not None and frac.endswith(b"0"):
            raise DERError("non-canonical trailing zero in GeneralizedTime")
        us = int((frac.decode("ascii") + "000000")[:6]) if frac else 0
        try:
            return datetime.datetime(yr, mo, dd, hh, mm, ss, us, tzinfo=datetime.timezone.utc)
        except ValueError as e:
            raise DERError("invalid GeneralizedTime date") from e
    raise DERError("expected UTCTime or GeneralizedTime")
