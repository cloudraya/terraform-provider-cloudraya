# A public IP is imported by its ID. The private IP it is attached to is
# looked up on the VM; it is kept, not released, when an imported address is
# destroyed.
terraform import cloudraya_public_ip.web <public_ip_id>
