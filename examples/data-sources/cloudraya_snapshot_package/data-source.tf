# Package names differ between CloudRaya environments; use the snapshot
# storage package listed in your catalog.
data "cloudraya_snapshot_package" "snap" {
  name = "Snapshot Storage"
}
