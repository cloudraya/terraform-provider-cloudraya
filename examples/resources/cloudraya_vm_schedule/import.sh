# A VM schedule entry is imported as "<vm_id>/<schedule_id>", because entries
# are only listed per VM.
terraform import 'cloudraya_vm_schedule.stop["Friday"]' <vm_id>/<schedule_id>
