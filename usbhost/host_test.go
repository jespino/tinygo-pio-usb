package usbhost_test

import (
	"testing"
	"time"

	"github.com/jespino/tinygo-pio-usb/internal/usbsim"
	"github.com/jespino/tinygo-pio-usb/usbhost"
)

// direct connects the host to a simulated device without a controller.
type direct struct{ *usbsim.Device }

func (d direct) Connected() bool { return !d.Unplugged }

func (d direct) BusReset() (usbhost.Speed, error) {
	d.Device.BusReset()
	return usbhost.FullSpeed, nil
}

func (d direct) Setup(addr uint8, p *[8]byte) error { return d.Device.Setup(addr, *p) }

func (d direct) In(addr, ep uint8, data1 bool, dst []byte) (int, error) {
	data, is1, err := d.Device.In(addr, ep, data1)
	if err != nil {
		return 0, err
	}
	if is1 != data1 {
		return 0, usbhost.ErrToggle
	}
	n := copy(dst, data)
	if n < len(data) {
		return n, usbhost.ErrOverflow
	}
	return n, nil
}

func enumerate(t *testing.T, sim *usbsim.Device) *usbhost.Device {
	t.Helper()
	dev, err := usbhost.New(direct{sim}).Enumerate()
	if err != nil {
		t.Fatal(err)
	}
	if err := dev.SetConfiguration(dev.Config[5]); err != nil {
		t.Fatal(err)
	}
	return dev
}

func TestDescriptors(t *testing.T) {
	dev := enumerate(t, &usbsim.Device{})
	if dev.Descriptor.VendorID() != 0x1234 || dev.Descriptor.ProductID() != 0x5678 {
		t.Error("wrong ids")
	}
	if s, err := dev.ReadString(dev.Descriptor.ManufacturerIndex()); s != "Acm" || err != nil {
		t.Error(s, err)
	}
	if s, err := dev.ReadString(2); s != "ñx" || err != nil {
		t.Error(s, err)
	}
	if _, err := dev.ReadString(9); err != usbhost.ErrStall {
		t.Error("got", err)
	}
	if _, err := dev.ReadString(1); err != nil {
		t.Error("endpoint 0 did not recover from a stall:", err)
	}
	if len(dev.Interfaces) != 2 || len(dev.Interfaces[0].Endpoints) != 3 {
		t.Fatal("wrong interfaces")
	}
	if e := dev.Endpoint(0x82); e == nil || e.Type != usbhost.Interrupt || e.MaxPacketSize != 8 || e.Interval != 1 {
		t.Errorf("wrong endpoint: %+v", e)
	}
	if err := dev.SetInterface(0, 1); err != nil {
		t.Fatal(err)
	}
	if e := dev.Endpoint(0x81); e == nil || e.MaxPacketSize != 32 {
		t.Error("alternate setting not used")
	}
	if dev.Endpoint(0x82) != nil {
		t.Error("endpoint of an inactive alternate setting")
	}
}

func TestInterruptEndpoint(t *testing.T) {
	sim := &usbsim.Device{}
	dev := enumerate(t, sim)
	ep := dev.Endpoint(0x82)
	var buf [64]byte
	if _, err := ep.Poll(buf[:]); err != usbhost.ErrNAK {
		t.Error("got", err)
	}
	if _, err := ep.Read(buf[:], 5*time.Millisecond); err != usbhost.ErrTimeout {
		t.Error("got", err)
	}
	sim.Reports = [][]byte{[]byte("12345678"), []byte("abc")}
	sim.LoseACKs = 1 // the repeated report must be received only once
	for _, want := range []string{"12345678", "abc"} {
		n, err := ep.Read(buf[:], time.Second)
		if err != nil || string(buf[:n]) != want {
			t.Errorf("got %q, %v, want %q", buf[:n], err, want)
		}
	}
	sim.Reports = [][]byte{[]byte("12345678")}
	if n, err := ep.Read(buf[:3], time.Second); n != 3 || err != usbhost.ErrOverflow {
		t.Error("overflow not reported:", n, err)
	}
	sim.Reports = [][]byte{[]byte("next")}
	if n, err := ep.Read(buf[:], time.Second); string(buf[:n]) != "next" {
		t.Error("toggle lost after an overflow:", err)
	}
}

func TestStallAndClearHalt(t *testing.T) {
	sim := &usbsim.Device{}
	dev := enumerate(t, sim)
	out := dev.Endpoint(0x01)
	if _, err := out.Write([]byte("a"), time.Second); err != nil { // leaves DATA1 next
		t.Fatal(err)
	}
	sim.Stalled = 0x01
	if _, err := out.Write([]byte("b"), time.Second); err != usbhost.ErrStall {
		t.Error("got", err)
	}
	if err := dev.ClearHalt(out); err != nil {
		t.Fatal(err)
	}
	if _, err := out.Write([]byte("c"), time.Second); err != nil || string(sim.Loop) != "ac" {
		t.Errorf("got %q, %v", sim.Loop, err)
	}
}

func TestControlOut(t *testing.T) {
	sim := &usbsim.Device{NAKs: 1}
	dev := enumerate(t, sim)
	data := []byte("a control request with more than one packet")
	s := usbhost.Setup{RequestType: 0x40, Request: 1, Length: uint16(len(data))}
	if n, err := dev.Control(s, data); n != len(data) || err != nil {
		t.Fatal(n, err)
	}
	last := sim.Requests[len(sim.Requests)-1]
	if string(last.Data) != string(data) {
		t.Errorf("device got %q", last.Data)
	}
	if _, err := dev.Control(s, data[:4]); err != usbhost.ErrShortBuffer {
		t.Error("got", err)
	}
}

func TestDirection(t *testing.T) {
	dev := enumerate(t, &usbsim.Device{})
	if _, err := dev.Endpoint(0x01).Read(make([]byte, 64), 0); err != usbhost.ErrDirection {
		t.Error("got", err)
	}
	if _, err := dev.Endpoint(0x81).Write(nil, 0); err != usbhost.ErrDirection {
		t.Error("got", err)
	}
}
