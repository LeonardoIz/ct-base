// Package hello is an example ct-init module: it adds `ct-init hello` and an init hook.
// Build a ct-init with it as in examples/module/ct-init-hello.
package hello

import (
	"fmt"
	"os"

	"github.com/LeonardoIz/ct-base/ctinit"
)

func init() {
	ctinit.RegisterCommand("hello", "hello [NAME]                   example module command", func(args []string) int {
		name := "world"
		if len(args) > 0 {
			name = args[0]
		}
		fmt.Printf("hello, %s\n", name)
		return 0
	})
	ctinit.RegisterHook("init", func(int) error {
		fmt.Fprintln(os.Stderr, "hello module: init hook")
		return nil
	})
}
