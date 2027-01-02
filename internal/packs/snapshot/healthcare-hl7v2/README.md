# healthcare-hl7v2

PHI mode first. Governs HL7 v2 ER7 interface engine traffic (`MSH`, `PV1`, `ORC` administrative headers only) for Mirth Connect, Rhapsody, and Cloverleaf bridges.

## Install

```sh
deedglass policy install healthcare-hl7v2
```

## Non-SaMD Boundary

Rules inspect only `request.hl7v2.msh`, `request.hl7v2.pv1.ward`, and `request.hl7v2.orc.control`. Patient demographics (`PID`), free-text notes (`NTE`), allergies (`AL1`), and clinical observations (`OBX-5`) are replaced with per-org salted HMAC-SHA256 digests (`phi.DigestWithSalt`) before policy evaluation or audit storage.
