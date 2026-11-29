# A load balancer rule is imported by its ID. Its public IP is kept, not
# released, when an imported rule is destroyed.
terraform import cloudraya_load_balancer.web <load_balancer_id>
