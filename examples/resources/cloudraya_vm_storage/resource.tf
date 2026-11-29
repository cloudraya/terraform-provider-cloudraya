data "cloudraya_vm_storage_package" "disk" {
  name = "Disk-50"
}

# A data disk attached to a virtual machine. CloudRaya creates every volume
# attached to a VM; clear virtual_machine_id later to detach it in place.
resource "cloudraya_vm_storage" "data" {
  name               = "web-01-data"
  region_id          = cloudraya_vm.web.region_id
  product_id         = data.cloudraya_vm_storage_package.disk.id
  virtual_machine_id = cloudraya_vm.web.id
}
