// Package https adds https:// to ct-init's http probes and `ct-init wait`. It is a separate
// module because crypto/tls adds about 1.5 MB to the binary. Build ct-init with it:
//
//	package main
//
//	import (
//		"github.com/LeonardoIz/ct-base/ctinit"
//		_ "github.com/LeonardoIz/ct-base/modules/https"
//	)
//
//	func main() { ctinit.Main() }
package https

import (
	"crypto/tls"
	"net"
	"time"

	"github.com/LeonardoIz/ct-base/ctinit"
)

func init() {
	ctinit.RegisterProbeScheme("https", "443", func(addr, serverName string, timeout time.Duration) (net.Conn, error) {
		// A probe checks that the service answers, not who it is: local probes usually hit
		// 127.0.0.1 or a self-signed certificate, so the certificate is not verified.
		return tls.DialWithDialer(&net.Dialer{Timeout: timeout}, "tcp", addr,
			&tls.Config{ServerName: serverName, InsecureSkipVerify: true}) // #nosec G402
	})
}
