package usbhost

import "errors"

// Descriptor types.
const (
	DescDevice        = 1
	DescConfiguration = 2
	DescString        = 3
	DescInterface     = 4
	DescEndpoint      = 5
	DescHID           = 0x21
	DescHIDReport     = 0x22
)

// ErrDescriptor is returned when a device sends a malformed descriptor.
var ErrDescriptor = errors.New("usb: invalid descriptor")

// DeviceDescriptor is a raw device descriptor.
type DeviceDescriptor [18]byte

func le16(b []byte) uint16 { return uint16(b[0]) | uint16(b[1])<<8 }

func (d *DeviceDescriptor) USBVersion() uint16       { return le16(d[2:]) }
func (d *DeviceDescriptor) Class() uint8             { return d[4] }
func (d *DeviceDescriptor) SubClass() uint8          { return d[5] }
func (d *DeviceDescriptor) Protocol() uint8          { return d[6] }
func (d *DeviceDescriptor) MaxPacketSize0() uint8    { return d[7] }
func (d *DeviceDescriptor) VendorID() uint16         { return le16(d[8:]) }
func (d *DeviceDescriptor) ProductID() uint16        { return le16(d[10:]) }
func (d *DeviceDescriptor) DeviceVersion() uint16    { return le16(d[12:]) }
func (d *DeviceDescriptor) ManufacturerIndex() uint8 { return d[14] }
func (d *DeviceDescriptor) ProductIndex() uint8      { return d[15] }
func (d *DeviceDescriptor) SerialIndex() uint8       { return d[16] }
func (d *DeviceDescriptor) NumConfigurations() uint8 { return d[17] }

// TransferType is the kind of transfer that an endpoint uses.
type TransferType uint8

const (
	Control TransferType = iota
	Isochronous
	Bulk
	Interrupt
)

// Interface is one alternate setting of an interface.
type Interface struct {
	Number, Alternate         uint8
	Class, SubClass, Protocol uint8
	// HIDReportLength is the size of the HID report descriptor, or 0.
	HIDReportLength uint16
	Endpoints       []*Endpoint
}

// Endpoint describes an endpoint other than endpoint 0.
type Endpoint struct {
	// Address is the endpoint number, plus 0x80 for IN endpoints.
	Address       uint8
	Type          TransferType
	MaxPacketSize uint16
	// Interval is the polling interval of an interrupt endpoint in ms.
	Interval uint8

	dev *Device
}

// IsIn reports whether the endpoint sends data to the host.
func (e *Endpoint) IsIn() bool { return e.Address&0x80 != 0 }

// parseConfiguration extracts the interfaces of a configuration descriptor.
func parseConfiguration(dev *Device, raw []byte) ([]*Interface, error) {
	if len(raw) < 9 || raw[1] != DescConfiguration {
		return nil, ErrDescriptor
	}
	var list []*Interface
	var cur *Interface
	for len(raw) > 0 {
		if len(raw) < 2 {
			return nil, ErrDescriptor
		}
		n := int(raw[0])
		if n < 2 || n > len(raw) {
			return nil, ErrDescriptor
		}
		d := raw[:n]
		raw = raw[n:]
		switch d[1] {
		case DescInterface:
			if n < 9 {
				return nil, ErrDescriptor
			}
			cur = &Interface{Number: d[2], Alternate: d[3], Class: d[5], SubClass: d[6], Protocol: d[7]}
			list = append(list, cur)
		case DescHID:
			// HID descriptor: the first class descriptor is the report one.
			if cur != nil && cur.Class == 3 && n >= 9 && d[6] == DescHIDReport {
				cur.HIDReportLength = le16(d[7:])
			}
		case DescEndpoint:
			if n < 7 || cur == nil {
				return nil, ErrDescriptor
			}
			size := le16(d[4:]) & 0x7ff
			typ := TransferType(d[3] & 3)
			if size == 0 || (size > 64 && typ != Isochronous) {
				// Not valid at low or full speed. Zero is used by some
				// alternate settings, and such an endpoint is unusable.
				if size > 64 {
					return nil, ErrDescriptor
				}
				continue
			}
			cur.Endpoints = append(cur.Endpoints, &Endpoint{
				Address: d[2] & 0x8f, Type: typ, MaxPacketSize: size, Interval: d[6], dev: dev,
			})
		}
	}
	return list, nil
}
