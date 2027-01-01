# homeplane-allocator

The DRA allocator for [Homeplane](https://homeplane.io) — Kubernetes-native
home automation. It allocates `ResourceClaims` whose consumer is a **Homeplane
XR** (Light, Switch, Cover, Thermostat, …) rather than a Pod.

The kube-scheduler only allocates device claims referenced by Pods, so the
claims Homeplane composes from XRs would stay `Pending` forever. This
controller watches those claims and binds each to a published DRA device.

```
XR (Light/Switch/…) ──composes──▶ ResourceClaim (consumer = XR, not Pod)
                                        │
                                homeplane-allocator  ◀─ watches pending claims
                                        │  match deviceSelector (CEL) vs ResourceSlices
                                        ▼
                             ResourceClaim.status.allocation ──▶ provider drives the device
```

## How it works

- Watches `ResourceClaims` on the Homeplane driver whose consumer reference is
  an XR and whose allocation is still empty.
- Evaluates the claim's CEL device selector against the published
  `ResourceSlices` (`resource.k8s.io/v1`), picks a free device, and writes
  `status.allocation` plus `reservedFor` (the owning XR) — the same shape the
  kube-scheduler would produce.
- Allocation is exclusive: one device per claim; a device already allocated to
  another claim is skipped.
- Pending claims retry when new `ResourceSlices` appear, and the allocator
  requeues a claim whose `DeviceClass` is not installed yet (install
  ordering) instead of failing it.

## Build & run

```sh
make build        # go build ./...
make test         # go test ./...
make run          # run against the current kubeconfig
make image        # local single-arch image (loaded into docker)
make image.push   # multi-arch build + push to ghcr.io/homeplaneio
```

Deployment manifests live in `deploy/`.

## License

Apache-2.0
