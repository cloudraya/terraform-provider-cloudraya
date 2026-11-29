# An empty ACL in a VPC. Add rules with cloudraya_network_acl_rule, and attach
# the ACL to a subnet through cloudraya_vpc_network's network_acl_id.
resource "cloudraya_network_acl" "app" {
  vpc_id = cloudraya_vpc.main.id
  name   = "app"
}
