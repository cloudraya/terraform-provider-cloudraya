# HTTP on a newly allocated public IP, spread over two private IPs.
resource "cloudraya_load_balancer" "web" {
  name           = "web-http"
  region_id      = cloudraya_vm.web.region_id
  vpc_network_id = cloudraya_vpc_network.app.id
  algorithm      = "round_robin"
  public_port    = 80
  private_port   = 8080
  private_ip_ids = [
    cloudraya_private_ip.web_a.id,
    cloudraya_private_ip.web_b.id,
  ]
}

# HTTPS on the same public IP. That address belongs to the rule above, so it
# is kept when this rule is destroyed.
resource "cloudraya_load_balancer" "web_tls" {
  name           = "web-https"
  region_id      = cloudraya_vm.web.region_id
  vpc_network_id = cloudraya_vpc_network.app.id
  public_ip_id   = cloudraya_load_balancer.web.public_ip_id
  algorithm      = "source"
  public_port    = 443
  private_port   = 8443
  private_ip_ids = cloudraya_load_balancer.web.private_ip_ids
}
