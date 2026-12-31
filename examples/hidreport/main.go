//go:build tinygo

// Prints the raw reports of a keyboard, mouse or any other HID device.
//
//	tinygo flash -target=pico -monitor ./examples/hidreport
package main

import (
	"machine"
	"time"

	piousb "github.com/jespino/tinygo-pio-usb"
	"github.com/jespino/tinygo-pio-usb/usbhost"
)

// D- is the next pin, GPIO17.
const pinDP = machine.GPIO16

func main() {
	piousb.SetSystemClock()
	time.Sleep(2 * time.Second) // time to open the serial monitor

	usb := piousb.New()
	if err := usb.Configure(piousb.Config{DP: pinDP}); err != nil {
		fail(err)
	}
	host := usbhost.New(usb)
	println("waiting for a device")
	for {
		if host.Connected() {
			if err := run(host); err != nil {
				println("error:", err.Error())
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// run prints reports until the device fails or is disconnected.
func run(host *usbhost.Host) error {
	dev, err := host.Enumerate()
	if err != nil {
		return err
	}
	if err := dev.SetConfiguration(dev.Config[5]); err != nil {
		return err
	}
	var inputs []*usbhost.Endpoint
	for _, i := range dev.Interfaces {
		if i.Class != 3 || i.Alternate != 0 {
			continue
		}
		for _, e := range i.Endpoints {
			if e.IsIn() && e.Type == usbhost.Interrupt {
				inputs = append(inputs, e)
			}
		}
	}
	println("HID endpoints:", len(inputs))
	var buf [64]byte
	for host.Connected() {
		for _, e := range inputs {
			n, err := e.Poll(buf[:])
			if err == usbhost.ErrNAK {
				continue
			}
			if err != nil {
				return err
			}
			print(e.Address&0xf, ":")
			for _, b := range buf[:n] {
				print(" ", string("0123456789abcdef"[b>>4]), string("0123456789abcdef"[b&0xf]))
			}
			println()
		}
		time.Sleep(time.Millisecond)
	}
	return usbhost.ErrDisconnected
}

func fail(err error) {
	for {
		println("error:", err.Error())
		time.Sleep(time.Second)
	}
}
