package main

import (
	"errors"
	"os"

	"github.com/Z33shan-Aamir/StrataVM/cli"
	"github.com/charmbracelet/log"
	"github.com/joho/godotenv"
)

func main() {
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Warn("Could not load .env file", "err", err)
	}
	cli.Execute()
}
