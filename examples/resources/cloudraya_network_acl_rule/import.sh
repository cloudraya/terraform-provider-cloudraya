# An ACL rule is imported as "<acl_id>/<rule_id>", because rules are only
# readable through their ACL.
terraform import cloudraya_network_acl_rule.ssh <acl_id>/<rule_id>
