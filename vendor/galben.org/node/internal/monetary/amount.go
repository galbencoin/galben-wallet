// Package monetary defines GLB amounts and the issuance schedule. Every
// calculation is exact until one documented rounding step, because all nodes
// must reach the same result.
package monetary

// Amount holds an unsigned 128-bit value in minimum units, in big-endian order.
type Amount [AmountSize]byte
