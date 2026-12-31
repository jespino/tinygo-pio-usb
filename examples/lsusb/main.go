//go:build tinygo

// Prints the descriptors of every device that is connected.
//
//	tinygo flash -target=pico -monitor ./examples/lsusb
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
		if !host.Connected() {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		dev, err := host.Enumerate()
		if err != nil {
			println("enumeration failed:", err.Error())
			time.Sleep(time.Second)
			continue
		}
		show(dev)
		for host.Connected() {
			time.Sleep(50 * time.Millisecond)
		}
		println("disconnected")
	}
}

func show(dev *usbhost.Device) {
	d := &dev.Descriptor
	print("device ")
	hex(d.VendorID(), 4)
	print(":")
	hex(d.ProductID(), 4)
	println(",", dev.Speed.String())
	for _, i := range []uint8{d.ManufacturerIndex(), d.ProductIndex()} {
		if s, err := dev.ReadString(i); err == nil && s != "" {
			println("  ", s)
		}
	}
	for _, i := range dev.Interfaces {
		println("  interface", i.Number, "alternate", i.Alternate,
			"class", i.Class, i.SubClass, i.Protocol)
		for _, e := range i.Endpoints {
			print("    endpoint 0x")
			hex(uint16(e.Address), 2)
			println(" type", uint8(e.Type), "size", e.MaxPacketSize, "interval", e.Interval)
		}
	}
}

func hex(v uint16, digits int) {
	for i := digits - 1; i >= 0; i-- {
		print(string("0123456789abcdef"[v>>(4*i)&0xf]))
	}
}

func fail(err error) {
	for {
		println("error:", err.Error())
		time.Sleep(time.Second)
	}
}
