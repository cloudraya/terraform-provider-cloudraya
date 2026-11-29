# Package names differ between CloudRaya environments; use the snapshot
# storage package listed in your catalog.
data "cloudraya_snapshot_package" "snap" {
  name = "Snapshot Storage"
}

resource "cloudraya_snapshot" "data" {
  name       = "web-01-data-before-upgrade"
  volume_id  = cloudraya_vm_storage.data.id
  product_id = data.cloudraya_snapshot_package.snap.id
}
