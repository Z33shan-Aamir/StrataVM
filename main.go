package main

import (
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/Z33shan-Aamir/StrataVM/network"
	"github.com/Z33shan-Aamir/StrataVM/vm"
	"github.com/joho/godotenv"
)

func main() {
	godotenv.Load()
	n, err := network.New("alice", "192.168.100.1/24")
	if err != nil {
		log.Panic("Can not create network")
	}
	if err = n.CreateTapDevice("my-vm", "br-alice"); err != nil {
		n.Logger.Fatal("can not create tap device", "err", err)
	}
	machine, err := vm.New("my-vm", "/tmp/myvm.socket", "./assets/kernel/vmlinux", "./scripts/image_management/rootfs.ext4", "my-vm", "ce:60:4a:73:30:30", "192.168.100.2", "192.168.100.1", "255.255.255.0", n, false, 1, 512)
	if err != nil {
		log.Panic("Can not create vm")
	}
	sigChan := make(chan os.Signal, 1)

	// Notify sigChan when an interrupt or terminate signal is received
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)

	fmt.Println("Program running. Press Ctrl+C to exit...")
	machine.Start()

	// This line blocks execution until a signal is received
	<-sigChan

	fmt.Println("\nShutdown signal received. Exiting cleanly.")

}
