# A public address NATed to a private IP managed alongside it.
resource "cloudraya_private_ip" "web_secondary" {
  virtual_machine_id = cloudraya_vm.web.id
}

resource "cloudraya_public_ip" "web" {
  vpc_id             = cloudraya_vpc.main.id
  virtual_machine_id = cloudraya_vm.web.id
  private_ip_id      = cloudraya_private_ip.web_secondary.id
}

# Without private_ip_id, CloudRaya acquires a new private IP for the address,
# and destroying the resource releases both.
resource "cloudraya_public_ip" "web_extra" {
  vpc_id             = cloudraya_vpc.main.id
  virtual_machine_id = cloudraya_vm.web.id
}
