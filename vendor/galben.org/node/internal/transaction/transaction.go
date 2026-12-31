package transaction

// Transaction identifies a concrete transaction independently of its
// untrusted wire type. Only pointers are used to avoid copying signatures.
type Transaction interface {
	transaction()
	TypeCode() uint8
}

// The unexported method closes the interface to the types in this package, so
// type switches over Transaction can be exhaustive.
func (*Transfer) transaction()          {}
func (*FeePayment) transaction()        {}
func (*BlockSubsidy) transaction()      {}
func (*StakeDeposit) transaction()      {}
func (*GenesisIssuance) transaction()   {}
func (*GenesisWithdrawal) transaction() {}
func (*BatchTransfer) transaction()     {}

// TypeCode returns the operation code of the Go type. It ignores the Type
// field, which could contain an unchecked value.
func (*Transfer) TypeCode() uint8          { return TypeTransfer }
func (*FeePayment) TypeCode() uint8        { return TypeFeePayment }
func (*BlockSubsidy) TypeCode() uint8      { return TypeBlockSubsidy }
func (*StakeDeposit) TypeCode() uint8      { return TypeStakeDeposit }
func (*GenesisIssuance) TypeCode() uint8   { return TypeGenesisIssuance }
func (*GenesisWithdrawal) TypeCode() uint8 { return TypeGenesisWithdrawal }
func (*BatchTransfer) TypeCode() uint8     { return TypeBatchTransfer }
