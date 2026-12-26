// Command sample is a small module with a few real dependencies.
package main

import (
	"fmt"

	"github.com/klauspost/compress/zstd"
	"github.com/spf13/cobra"
)

func compressed(s string) (int, error) {
	w, err := zstd.NewWriter(nil)
	if err != nil {
		return 0, err
	}
	return len(w.EncodeAll([]byte(s), nil)), w.Close()
}

func main() {
	cmd := &cobra.Command{Use: "sample", RunE: func(*cobra.Command, []string) error {
		n, err := compressed("dependency cache")
		fmt.Println(n)
		return err
	}}
	cobra.CheckErr(cmd.Execute())
}
