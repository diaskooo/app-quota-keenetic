package main

import (
	"fmt"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
	"os"
)

func main() {
	c, err := store.LoadConfig(os.Args[1])
	if err != nil {
		fmt.Println("INVALID:", err)
		os.Exit(1)
	}
	fmt.Printf("OK: %d groups, %d rules\n", len(c.Groups), len(c.Rules))
}
