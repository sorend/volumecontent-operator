# API group migration

The supported API is `content.sorend.github.com/v1alpha1`. Early demo installations
used `content.storage.example.io/v1alpha1`. Kubernetes treats these as distinct
resource types; changing an object's apiVersion does not rename the old object.

The corrected chart installs only the new CRD. Controller labels, annotations,
finalizers, PVC reservations, and the leader-election lease use the corrected group
prefix. Do not run old and new resources against the same PVC at the same time.

## Retain content while migrating

1. Inventory the old resources and save their desired specifications. Keep the old
   controller running during this step. Do not copy resource UIDs, owner references,
   status, or finalizers into the replacement manifests.

   ```sh
   kubectl get volumecontents.content.storage.example.io -A
   ```

2. Delete each old **VolumeContent**, not its PVC. The old controller finalizer stops
   owned workers and releases the PVC reservation. Wait for deletion to finish;
   never force-remove the finalizer. Existing published files and the PVC are retained.

   For the standalone demo:

   ```sh
   kubectl -n volumecontent-demo delete \
     volumecontents.content.storage.example.io operator-source --timeout=2m
   kubectl -n volumecontent-demo get pvc operator-source
   ```

3. Publish the corrected controller/worker images, then update the operator chart
   revision and image references together. For a GitOps-managed installation, commit
   and push that deployment change and let Argo CD perform the upgrade. Check that
   the new CRD is Established and the new controller has rolled out.

   ```sh
   kubectl wait --for=condition=Established \
     crd/volumecontents.content.sorend.github.com --timeout=2m
   ```

   **Do not remove/prune the old CRD while old VolumeContent instances remain.**
   CRD deletion deletes every instance of that resource type. The corrected Helm
   chart does not include the old CRD; Argo CD may prune it on upgrade. For manual
   Helm installations, old CRD cleanup is a separate action after the old resources
   and controller are retired.

4. Apply replacement manifests using `content.sorend.github.com/v1alpha1`, referencing
   the same PVC and target directory. Retained filesystem ownership metadata is
   compatible when the VolumeContent namespace/name is unchanged. The new controller
   reconciles and records its own status instead of trusting old status.

   For the standalone demo:

   ```sh
   kubectl apply -k examples/zerofs-ninep-demo
   kubectl -n volumecontent-demo wait --for=condition=Ready \
     volumecontents.content.sorend.github.com/operator-source --timeout=10m
   ```

5. Rerun the demo verification against the retained PVC, if desired. Delete only the
   completed verification Job before recreating it; do not delete the demo namespace
   or PVC. The `zerofs-ninep` StorageClass's Delete reclaim policy removes volume data
   if the PVC is deleted.

This repository correction does not itself migrate live resources or delete storage.
