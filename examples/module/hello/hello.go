// Package hello is an example ct module: it adds `ct hello` and an init hook.
// Build a ct with it as in examples/module/ct-hello.
package hello

import (
	"fmt"
	"os"

	"github.com/LeonardoIz/ct-base/ct"
)

func init() {
	ct.RegisterCommand("hello", "hello [NAME]                   example module command", func(args []string) int {
		name := "world"
		if len(args) > 0 {
			name = args[0]
		}
		fmt.Printf("hello, %s\n", name)
		return 0
	})
	ct.RegisterHook("init", func(int) error {
		fmt.Fprintln(os.Stderr, "hello module: init hook")
		return nil
	})
}
