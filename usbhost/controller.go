// Package usbhost is a small, blocking USB host stack: device enumeration plus
// control, bulk and interrupt transfers, on top of a [Controller] that can run
// single USB transactions.
//
// It supports one low-speed or full-speed device connected directly to the
// controller. Hubs and isochronous transfers are not supported.
//
// Nothing in this package is safe for concurrent use: drive a host and its
// device from a single goroutine, or guard them with a mutex.
package usbhost

import "errors"

// Speed is the bus speed of the attached device.
type Speed uint8

const (
	FullSpeed Speed = iota // 12 Mbps
	LowSpeed               // 1.5 Mbps
)

func (s Speed) String() string {
	if s == LowSpeed {
		return "low speed (1.5 Mbps)"
	}
	return "full speed (12 Mbps)"
}

// Errors returned by a [Controller] for a single transaction.
var (
	// ErrNAK means the device has no data, or no room for data, right now.
	ErrNAK = errors.New("usb: NAK")
	// ErrStall means the endpoint is halted or the request is not supported.
	ErrStall = errors.New("usb: stall")
	// ErrNoResponse means the device did not answer.
	ErrNoResponse = errors.New("usb: no response")
	// ErrBus means the answer was corrupted.
	ErrBus = errors.New("usb: bus error")
	// ErrToggle means a data packet had the wrong DATA0/DATA1 PID. The
	// controller acknowledged and dropped it: it repeats the previous packet,
	// whose acknowledgement the device missed.
	ErrToggle = errors.New("usb: data toggle mismatch")
	// ErrOverflow means the device sent more data than fits in the buffer. The
	// packet was acknowledged and the part that fits was stored.
	ErrOverflow = errors.New("usb: packet larger than buffer")
	// ErrDisconnected means that there is no device on the bus.
	ErrDisconnected = errors.New("usb: device disconnected")
)

// Controller runs single USB transactions. It is also responsible for sending
// the start of frame packets that keep the device awake.
type Controller interface {
	// Connected reports whether a device is attached. After a disconnection
	// it reports false until the next call to it, even if a device was
	// plugged in again in the meantime.
	Connected() bool
	// BusReset resets the bus and starts sending frames.
	BusReset() (Speed, error)
	// Setup sends a SETUP packet to endpoint 0.
	Setup(addr uint8, packet *[8]byte) error
	// In receives one packet of up to 64 bytes. data1 is the expected toggle.
	In(addr, ep uint8, data1 bool, dst []byte) (int, error)
	// Out sends one packet of up to 64 bytes.
	Out(addr, ep uint8, data1 bool, src []byte) error
}
