# Allow SSH from anywhere, evaluated first.
resource "cloudraya_network_acl_rule" "ssh" {
  acl_id       = cloudraya_network_acl.app.id
  rule_number  = 10
  protocol     = "TCP"
  action       = "Allow"
  traffic_type = "Ingress"
  source_cidr  = "0.0.0.0/0"
  start_port   = "22"
  end_port     = "22"
}

# Allow ping from inside the network; CloudRaya numbers it after the others.
resource "cloudraya_network_acl_rule" "ping" {
  acl_id       = cloudraya_network_acl.app.id
  protocol     = "ICMP"
  action       = "Allow"
  traffic_type = "Ingress"
  source_cidr  = "10.0.0.0/8"
  icmp_type    = "8"
  icmp_code    = "0"
}
