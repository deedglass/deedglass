"""Deed v2 (ADR-109) in the Python SDK verifier: ML-DSA-65 + Ed25519 verification and v2 parity."""

from __future__ import annotations

import base64
import copy
import json

import pytest

from deedglass.verify import KeySet, Verifier, VerifyError, canonicalize, parse_key_set, split_lines, verify_deed
from deedglass.verify._report import cannot_determine

from .conftest import repo

V2KEYS = "testdata/deeds/v2/keys.json"


def first_failure(
    path: str, keys_path: str = V2KEYS, *, strict: bool = False
) -> tuple[str | None, int | None, str | None]:
    ks = parse_key_set(repo(keys_path).read_bytes())
    v = Verifier(ks, strict=strict, keys_pinned=True)
    data = repo(path).read_bytes()
    if path.endswith(".jsonl"):
        v.chain(split_lines(data), path)
    else:
        v.loose(data, path)
    f = v.report().failures
    return (f[0].code, f[0].seq, f[0].field) if f else (None, None, None)


def test_key_set_with_unknown_algorithm_is_kept() -> None:
    ks = parse_key_set(repo(V2KEYS).read_bytes())
    algs = {k.alg for k in ks.keys}
    assert {"Ed25519", "ML-DSA-65", "SLH-DSA-SHA2-128s"} <= algs


def test_v2_dual_sealed_and_chains_verify() -> None:
    for path in (
        "testdata/deeds/v2/valid/01-ed25519-only.json",
        "testdata/deeds/v2/valid/03-dual-sealed.json",
        "testdata/deeds/v2/valid/04-dual-sealed-2046.json",
        "testdata/deeds/v2/valid/chain-v1-then-v2.jsonl",
        "testdata/deeds/v2/valid/chain-across-pq-rotation.jsonl",
    ):
        assert first_failure(path) == (None, None, None), path
    assert cannot_determine("unsupported_version") and cannot_determine("unsupported_algorithm")


def test_v2_tampered_mldsa_sig_rejected() -> None:
    raw = json.loads(repo("testdata/deeds/v2/valid/03-dual-sealed.json").read_text())
    sig = raw["seals"][1]["seal"]
    flipped = sig[:20] + ("A" if sig[20] != "A" else "B") + sig[21:]
    raw["seals"][1]["seal"] = flipped
    ks = parse_key_set(repo(V2KEYS).read_bytes())
    with pytest.raises(VerifyError) as err:
        verify_deed(canonicalize(raw), ks)
    assert err.value.code == "seal_invalid"


def test_v2_vectors_and_parity_corpus_200() -> None:
    expected = json.loads(repo("testdata/deeds/v2/expected.json").read_text())
    for rel, want in expected.items():
        if rel.endswith(".cose"):
            continue
        keys_path = "testdata/deeds/" + want["keys"] if want.get("keys") else V2KEYS
        got = first_failure("testdata/deeds/" + rel, keys_path)
        assert got == (want["code"], want["seq"], want["field"]), rel
        if want.get("strict_code"):
            assert first_failure("testdata/deeds/" + rel, keys_path, strict=True)[0] == want["strict_code"]

    for d in sorted(repo("testdata/deeds/v2/invalid").iterdir()):
        want = json.loads((d / "expected.json").read_text())
        fn = "deeds.jsonl" if (d / "deeds.jsonl").exists() else "deed.json"
        kp = f"testdata/deeds/v2/invalid/{d.name}/keys.json" if (d / "keys.json").exists() else V2KEYS
        assert first_failure(f"testdata/deeds/v2/invalid/{d.name}/{fn}", kp) == (
            want["code"],
            want["seq"],
            want["field"],
        ), d.name

    ks = KeySet.from_json(repo(V2KEYS).read_bytes())
    cases = [json.loads(ln) for ln in repo("testdata/deeds/v2/parity/corpus-200.jsonl").read_text().splitlines()]
    exp = json.loads(repo("testdata/deeds/v2/parity/corpus-200.expected.json").read_text())
    assert len(cases) == 200
    diffs = []
    for c in cases:
        deeds = [base64.b64decode(d) for d in c["deeds"]]
        v = Verifier(ks, strict=c["strict"], keys_pinned=True)
        if c["chain"]:
            v.chain(deeds, "corpus")
        else:
            v.loose(deeds[0], "corpus")
        rep = v.report()
        f = rep.failures[0] if rep.failures else None
        got = {
            "case": c["case"],
            "valid": f is None,
            "code": f.code if f else None,
            "seq": f.seq if f else None,
            "field": f.field if f else None,
            "deeds": rep.deeds,
        }
        if got != exp[c["case"] - 1]:
            diffs.append((c["case"], c["kind"], got, exp[c["case"] - 1]))
    assert diffs == []


def test_ed25519_alone_after_2035_is_seal_missing() -> None:
    assert first_failure("testdata/deeds/v2/invalid/ed25519-alone-2035-v1/deed.json")[0] == "seal_missing"


def test_v1_deed_after_a_pq_key_is_active_is_seal_missing() -> None:
    raw_keys = json.loads(repo(V2KEYS).read_text())
    q = next(k for k in raw_keys["keys"] if k["alg"] == "ML-DSA-65")
    q["activated_at"] = "2026-10-01T00:00:00.000Z"
    ks_active_pq = parse_key_set(json.dumps(raw_keys))
    v = Verifier(ks_active_pq, keys_pinned=True)
    v.loose(repo("testdata/deeds/valid/01-action-verified-l2.json").read_bytes(), "deed")
    f = v.report().failures
    assert f and f[0].code == "seal_missing"


def test_v2_envelope_with_missing_or_reordered_seals_rejected() -> None:
    raw = json.loads(repo("testdata/deeds/v2/valid/03-dual-sealed.json").read_text())
    ks = parse_key_set(repo(V2KEYS).read_bytes())

    missing = copy.deepcopy(raw)
    missing["seals"] = missing["seals"][:1]
    with pytest.raises(VerifyError) as err:
        verify_deed(canonicalize(missing), ks)
    assert err.value.code == "seal_missing"

    reordered = copy.deepcopy(raw)
    reordered["seals"] = list(reversed(reordered["seals"]))
    with pytest.raises(VerifyError) as err2:
        verify_deed(canonicalize(reordered), ks)
    assert err2.value.code == "seal_key_mismatch"
