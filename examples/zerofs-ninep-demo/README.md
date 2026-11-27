# Self-source demo on ZeroFS 9P

This standalone demo materializes the operator's own Git repository at commit
`e279585db80de3e493ba445e0fc50bce636b4adc` into a 1 GiB `zerofs-ninep` PVC.
It is applied directly with kubectl, not managed by Argo CD. The operator itself
must already be running and its CRD installed. The StorageClass and its existing
CSI credentials must be available in the cluster.

This manifest uses `content.sorend.github.com/v1alpha1`. If the demo was previously
installed using the placeholder API group, migrate its VolumeContent before applying
the new manifest; see [API group migration](../../docs/api-group-migration.md). Keep
the existing PVC and its contents throughout that migration.

Only resources in the dedicated `volumecontent-demo` namespace are used. The
StorageClass uses WaitForFirstConsumer: the synchronization Job is the first
consumer and triggers provisioning. Files are published beneath
`/operator-source/current` on the PVC. Repository scripts are copied only as data,
never executed, and the `.git` database is not included.

## Run

From the repository root:

```sh
kubectl apply -k examples/zerofs-ninep-demo
kubectl -n volumecontent-demo wait --for=condition=Ready \
  volumecontent/operator-source --timeout=10m
kubectl apply -f examples/zerofs-ninep-demo/verify.yaml
kubectl -n volumecontent-demo wait --for=condition=Complete \
  job/operator-source-verify --timeout=5m
kubectl -n volumecontent-demo logs job/operator-source-verify
```

The verification Job mounts the PVC read-only. It checks the active symlink,
expected source files, absence of `.git`, and the exact SHA-256 of the pinned
commit's `go.mod`. It exits rather than leaving a permanent consumer Pod running.
The verification Job is deliberately not part of the kustomization: run it only
after VolumeContent is Ready. To repeat verification, delete just that Job and
apply `verify.yaml` again.

Inspect synchronization with:

```sh
kubectl -n volumecontent-demo get volumecontents,pvc,jobs,pods
kubectl -n volumecontent-demo describe volumecontent operator-source
kubectl -n volumecontent-demo get events --sort-by=.metadata.creationTimestamp
```

Successful synchronization Jobs are cleaned up by the controller, so status on
VolumeContent is the durable record. A final failed synchronization Job is retained
for logs. Do not force-remove the VolumeContent finalizer while a worker is running.

## Cleanup

Deleting only the VolumeContent leaves the PVC and published content intact:

```sh
kubectl -n volumecontent-demo delete volumecontent operator-source
```

To remove the entire demo, including its storage:

```sh
kubectl delete namespace volumecontent-demo
```

**The StorageClass has reclaimPolicy Delete.** Deleting this demo namespace/PVC
deletes the demo volume's data. Nothing in this demo changes the StorageClass,
CSI driver, operator deployment, or existing application PVCs.
