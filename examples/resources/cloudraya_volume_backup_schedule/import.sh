# A backup schedule is imported by the ID of its volume: a volume has at most
# one schedule, and the API looks it up by volume.
terraform import cloudraya_volume_backup_schedule.data <volume_id>
