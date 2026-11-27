# VolumeContent Operator

Declaratively publish Git content to existing Kubernetes PersistentVolumeClaims.
A Kubebuilder/controller-runtime controller creates temporary Jobs; a separate Go
worker fetches an exact commit, stages its files on the PVC, and atomically switches
a `current` symlink. Applications read local files without synchronization sidecars.

## MVP scope

- Namespaced `content.sorend.github.com/v1alpha1` VolumeContent API.
- HTTPS/SSH Git sources, full lowercase 40-character commit SHAs, directory selection.
- Public repositories and Secret-mounted HTTPS or SSH credentials.
- `Revisioned` publication, release retention, and `OnChange` reconciliation.
- Ready/Available/Reconciling/Stalled conditions, lifecycle events, bounded retries.
- Sequential Jobs, restart recovery, PVC UID replacement detection, retained content.
- Basic RWX and RWO scheduling; unused RWOP volumes only.
- Minimal Helm installation and static-site example, with optional Argo CD manifests.

No Flux dependency, admission webhook, cert-manager requirement, source polling,
Mirror strategy, drift scanning, content builds, OCI/S3 sources, or CSI integration.
**One VolumeContent reserves one PVC in this MVP**, even for different target paths.
The controller uses an optimistic-concurrency-protected PVC annotation to prevent
multiple writers. Target claim/path are immutable; recreate the resource to change them.

## Build and install

Develop with Go 1.26+, Git, Docker, kubectl, and Helm. The scaffold uses Kubernetes
1.37 libraries; envtest and Kind validate against their selected Kubernetes versions.
Older cluster versions have not been validated.

### GitHub Actions images

The `CI` workflow in `.github/workflows/test.yml` runs tests, checks generated
manifests and Helm charts, then builds and publishes both images to GHCR:

- `ghcr.io/sorend/volumecontent-controller`
- `ghcr.io/sorend/volumecontent-worker`

Each image tag is a multi-platform manifest containing `linux/amd64` and `linux/arm64`.
Go binaries are cross-compiled on the native build host; QEMU handles ARM64 package
installation in the worker runtime. CI verifies both architectures in the published
manifest and records the image digests in its run summary.

| Trigger | Published tags on both images |
| --- | --- |
| Push to `main` | `main`, `sha-<full-commit-sha>` |
| Push a stable release tag such as `v0.1.0` | `v0.1.0`, `latest`, `sha-<full-commit-sha>` |
| Push a prerelease tag such as `v0.2.0-rc.1` | `v0.2.0-rc.1`, `sha-<full-commit-sha>` (does not update `latest`) |
| Manual CI run on `main` | Same tags as a push to `main` |
| Pull request or other branch | Tests only; no publication |

Publication uses the repository's `GITHUB_TOKEN` with `packages: write`; no custom
registry secret is required. Image labels link packages to the source repository.
After the first successful run, make both GHCR packages **public** in their package
settings for unauthenticated cluster pulls, or configure imagePullSecrets for private
packages. Organization/package access policies must allow this repository to publish.

Push the code to `main` to publish development images. Push a `v0.1.0` Git tag to
publish the chart's default release images. A workflow added locally does not publish
anything until it is pushed and GitHub Actions successfully runs.

After a successful main-branch build, install with:

```sh
helm upgrade --install volumecontent ./charts/volumecontent-operator \
  --namespace volumecontent-system --create-namespace \
  --set controller.image=ghcr.io/sorend/volumecontent-controller:main \
  --set worker.image=ghcr.io/sorend/volumecontent-worker:main
```

For production, replace `main` with a matching release, `sha-<full-commit-sha>` tag,
or the corresponding image digest from the CI summary. Forks publish under their
lowercased repository owner; override the chart image paths accordingly.

### Local builds

You can also build/push both images into a registry your cluster can access:

```sh
export IMG=your-registry/volumecontent-controller:v0.1.0
export WORKER_IMG=your-registry/volumecontent-worker:v0.1.0
make docker-build docker-push
make docker-build-worker docker-push-worker
make chart
helm upgrade --install volumecontent ./charts/volumecontent-operator \
  --namespace volumecontent-system --create-namespace \
  --set controller.image="$IMG" --set worker.image="$WORKER_IMG"
```

Local multi-platform publishing is available with `make docker-buildx
docker-buildx-worker`; its default `PLATFORMS` is `linux/amd64,linux/arm64`. Use a
Buildx builder with ARM64 emulation or native ARM64 support for the worker runtime.

The chart installs the CRD, controller, service account, and RBAC only. Use pinned
image tags/digests. For private worker registries, configure imagePullSecrets on the
namespace's default ServiceAccount; chart `imagePullSecrets` applies to the controller.
Helm does not upgrade CRDs from `crds/`: apply `config/crd/bases/` explicitly before
upgrading the release when the schema changes. Install only one
operator for a given set of namespaces.

Kustomize is also available: `make deploy IMG="$IMG"`, then set the worker image
on the Deployment with `kubectl set env -n volumecontent-operator-system
deployment/volumecontent-operator-controller-manager WORKER_IMAGE="$WORKER_IMG"`.
The Kustomize default worker is the local development image `volumecontent-worker:dev`.

## Quick example

`kubectl apply -k config/samples` creates a PVC and materializes the pinned
octocat/Hello-World repository (a `README` fixture, not a rendered website).
Your cluster must have a default filesystem storage class, or edit the sample PVC.

```yaml
apiVersion: content.sorend.github.com/v1alpha1
kind: VolumeContent
metadata:
  name: homepage
spec:
  source:
    git:
      repository: https://github.com/octocat/Hello-World.git
      revision: 7fd1a60b01f91b314f59955a4e4d4e80d8edf11d
      path: .
  target:
    claimName: homepage
    path: /website
  strategy:
    type: Revisioned
    retainRevisions: 2
```

For an actual page, publish this repository, then install the example chart:

```sh
helm install homepage ./examples/static-website \
  --set content.revision=<full-published-commit-sha>
kubectl port-forward service/homepage 8080:80
```

The application mounts the whole PVC read-only and serves `/content/website/current`.
Do **not** use `subPath` to mount `current`: that can pin the application to the old
release. The managed directory must start empty, or already contain this resource's
ownership metadata. Other directories on the PVC are left intact.

```text
website/
  .volumecontent/         # ownership, lock, staging and release metadata
  releases/<identity>/    # application files only
  current -> releases/<identity>
```

## Private repositories

Set `spec.source.git.secretRef.name` to a Secret in the same namespace. The controller
does not read Secrets; Kubernetes mounts the Secret into the worker. Credentials
are not put in arguments, events, or status. Argo CD credentials are not inherited.

HTTPS Secrets contain `username` and `password` (a token may be the password):

```sh
kubectl create secret generic git-auth \
  --from-file=username=./username --from-file=password=./token
```

SSH Secrets contain `ssh-privatekey` and `known_hosts`. Supply host keys obtained
through a trusted channel; host key verification is never disabled. Use
`ssh://git@host/org/repo.git` or `git@host:org/repo.git`. Embedded HTTPS credentials,
SSH passwords, HTTP, local paths, and Git transport helpers are rejected.

## Reconciliation and failure behavior

Content identity includes repository, commit, selected path, PVC UID, target path,
retention, Secret reference, worker image, and a manual request token. It is an
identity hash, **not** a digest of filesystem bytes. Secret data changes do not
automatically trigger Jobs. Force a fresh fetch after credential changes with:

```sh
kubectl annotate volumecontent homepage \
  content.sorend.github.com/reconcile-request="$(date +%s)" --overwrite
```

- Jobs are deterministic per resource UID, identity, and attempt. Updates run
  sequentially; an old Job finishes before the next desired identity is applied.
- Four Job attempts, with 15s/30s/60s retry delays; each Job has a 30-minute deadline.
  The retry budget survives controller restarts. Spec/request changes reset it.
- Only `JobComplete=True` after worker pods stop records a successful publication.
  Failure preserves the previous active release. Retention failures after activation
  are logged as warnings; publication remains successful.
- Recorded successful/intermediate failed Jobs are cleaned up. The last failed Job
  is kept until the identity changes or the resource is deleted, for troubleshooting.
- `Available` means the controller last published content to the current PVC UID;
  it is not a continuous filesystem or storage-health check.
- `suspend: true` prevents new Jobs. Running Jobs finish and their results are recorded.
- Deletion stops workers and releases the PVC reservation, but retains content and
  the PVC. Do not forcibly remove finalizers or force-delete workers on unreachable
  nodes: that bypasses serialization guarantees. Stop/delete VolumeContents before
  uninstalling the operator. Deleting the sample kustomization also deletes its PVC.

## Storage and security boundaries

RWO Jobs use scheduler node affinity to colocate with existing consumers, never
`nodeName`. Conflicting consumers stall reconciliation. Workload movement or mount
failures are handled by the Job deadline and bounded retry; this MVP does not migrate
an in-flight worker. RWX is scheduled normally. Actively consumed RWOP is rejected.
With WaitForFirstConsumer/local storage, the Job can choose initial placement: arrange
the intended application topology before synchronization.

Workers run as UID/GID 65532 with fsGroup 65532, no API token, no capabilities,
no privilege escalation, and a read-only root filesystem. The CSI driver must permit
that identity to write, and must support local rename/symlink semantics and advisory
locking. Non-root fsGroup handling/root-squashed NFS may require administrator setup.
CSI/Kubernetes fsGroup handling may change ownership/permissions across the PVC,
even though the worker only changes file content inside its managed directory.

Paths are confined with Go `os.Root`; traversal, repository symlinks/hard links,
special files, submodules and LFS pointers are rejected. Git hooks/build scripts are
not executed. Archive extraction is limited to 1 GiB and 100,000 entries; Git workspace
has a 2 GiB emptyDir size limit. These are MVP defaults, not a comprehensive defense
against network/packfile resource exhaustion. Managed directories must not have other
writers. Atomic activation is local, not crash-durable or a distributed transaction;
asynchronous storage replicas can receive the link before its files.

**Permission to create VolumeContent is security-sensitive:** the controller can mount
namespace PVCs and Secrets. Use only in trusted namespaces; tenant authorization and
network egress controls are administrators' responsibility.

## Development

```sh
make manifests generate chart  # generated CRD, RBAC and DeepCopy files
make build                     # controller and worker binaries
make test                      # unit tests + real API-server envtest
make lint-fix
make test-e2e                  # isolated Kind cluster; Docker and network required
```

E2E tests build/load both images, deploy the controller, exercise a real Git worker
and RWO reader, verify failed revisions preserve content, and verify retained deletion.
They use a dedicated kubeconfig without changing the normal kubectl context. A failed
run leaves the dedicated cluster for inspection; `make cleanup-test-e2e` removes it.
No production cluster or Syncthing node-migration tests are implied.

Optional GitOps examples are in `examples/argocd/`; these are manifests, not controller
integrations. The source revision must belong to the actual content repository.

Early installations using the placeholder API group require an explicit resource
migration before upgrading; see [API group migration](docs/api-group-migration.md).

## License

Apache-2.0. See [LICENSE](LICENSE).
