// Package protocol holds the definitions shared by every consensus module:
// network identity, block timing and the canonical binary encoding.
package protocol

import (
	"encoding/binary"
	"errors"
)

// ErrTrailingData reports a frame with extra bytes at the end.
var ErrTrailingData = errors.New("unexpected trailing data")

// Encoder appends fields without length prefixes or padding.
type Encoder []byte

// Uint16 and Uint64 append integers in big-endian order.
func (e *Encoder) Uint16(v uint16) { *e = binary.BigEndian.AppendUint16(*e, v) }
func (e *Encoder) Uint64(v uint64) { *e = binary.BigEndian.AppendUint64(*e, v) }
