# Stop a development VM in the evening and start it again in the morning.
resource "cloudraya_vm_schedule" "stop" {
  for_each           = toset(["Monday", "Tuesday", "Wednesday", "Thursday", "Friday"])
  virtual_machine_id = cloudraya_vm.dev.id
  day                = each.key
  time               = "20:00"
  action             = "stop"
}

resource "cloudraya_vm_schedule" "start" {
  for_each           = toset(["Monday", "Tuesday", "Wednesday", "Thursday", "Friday"])
  virtual_machine_id = cloudraya_vm.dev.id
  day                = each.key
  time               = "07:30"
  action             = "start"
}
