# Snapshot the data disk every Sunday at 03:00, keeping the last four.
resource "cloudraya_volume_backup_schedule" "data" {
  volume_id   = cloudraya_vm_storage.data.id
  frequency   = "weekly"
  day_of_week = "sunday"
  time        = "03:00"
  retention   = 4
}
