package protocol

import (
	"encoding/binary"
	"errors"
	"io"
)

var (
	ErrTrailingData = errors.New("unexpected trailing data")
	ErrFieldSize    = errors.New("incorrect fixed field size")
)

// Encoder appends fields without length prefixes or padding.
type Encoder []byte

func (e *Encoder) Uint8(v uint8)   { *e = append(*e, v) }
func (e *Encoder) Uint16(v uint16) { *e = binary.BigEndian.AppendUint16(*e, v) }
func (e *Encoder) Uint32(v uint32) { *e = binary.BigEndian.AppendUint32(*e, v) }
func (e *Encoder) Uint64(v uint64) { *e = binary.BigEndian.AppendUint64(*e, v) }

// Fixed also supports unsigned integers wider than 64 bits in wire order.
func (e *Encoder) Fixed(src []byte, size int) error {
	if len(src) != size {
		return ErrFieldSize
	}
	*e = append(*e, src...)
	return nil
}

// Decoder reads a single frame. A failed read does not consume any bytes.
type Decoder struct {
	data []byte
}

func NewDecoder(data []byte) *Decoder {
	return &Decoder{data: data}
}

func (d *Decoder) take(n int) ([]byte, error) {
	if len(d.data) < n {
		return nil, io.ErrUnexpectedEOF
	}
	field := d.data[:n]
	d.data = d.data[n:]
	return field, nil
}

func (d *Decoder) Uint8() (uint8, error) {
	b, err := d.take(1)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}

func (d *Decoder) Uint16() (uint16, error) {
	b, err := d.take(2)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint16(b), nil
}

func (d *Decoder) Uint32() (uint32, error) {
	b, err := d.take(4)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint32(b), nil
}

func (d *Decoder) Uint64() (uint64, error) {
	b, err := d.take(8)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint64(b), nil
}

func (d *Decoder) Fixed(dst []byte) error {
	b, err := d.take(len(dst))
	if err != nil {
		return err
	}
	copy(dst, b)
	return nil
}

func (d *Decoder) Finish() error {
	if len(d.data) != 0 {
		return ErrTrailingData
	}
	return nil
}
