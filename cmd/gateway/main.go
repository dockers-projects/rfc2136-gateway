// Command gateway translates authenticated RFC2136 DNS-01 updates into
// Kubernetes DNSEndpoint resources.
package main

import "example.org/rfc2136-gateway/pkg/gateway"

func main() {
	gateway.Run()
}
