// ct-init with https:// probes (see modules/https).
package main

import (
	"github.com/LeonardoIz/ct-base/ctinit"
	_ "github.com/LeonardoIz/ct-base/modules/https"
)

func main() { ctinit.Main() }
