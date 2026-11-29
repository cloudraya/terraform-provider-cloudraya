resource "cloudraya_security_profile" "web" {
  name = "web"
  rules = [
    { protocol = "TCP", source_cidr = "0.0.0.0/0", start_port = "80", end_port = "80" },
    { protocol = "TCP", source_cidr = "0.0.0.0/0", start_port = "443", end_port = "443" },
    { protocol = "ICMP", source_cidr = "0.0.0.0/0", icmp_type = "8", icmp_code = "0" },
  ]
}
