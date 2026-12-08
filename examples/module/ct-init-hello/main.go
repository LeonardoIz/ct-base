// A ct-init build with the hello module compiled in. Outside this repo, the same main.go
// in your own module plus `go get github.com/LeonardoIz/ct-base@<version> <your module>`.
package main

import (
	"github.com/LeonardoIz/ct-base/ctinit"

	_ "github.com/LeonardoIz/ct-base/examples/module/hello"
)

func main() { ctinit.Main() }
