# A second private address on a VM, from the VM's subnet.
resource "cloudraya_private_ip" "web_secondary" {
  virtual_machine_id = cloudraya_vm.web.id
}
