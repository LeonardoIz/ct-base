// ct with https:// probes (see modules/https).
package main

import (
	"github.com/LeonardoIz/ct-base/ct"
	_ "github.com/LeonardoIz/ct-base/modules/https"
)

func main() { ct.Main() }
