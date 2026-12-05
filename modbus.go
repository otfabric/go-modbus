// SPDX-License-Identifier: MIT

package modbus

import (
	"github.com/otfabric/go-modbus/internal/protocol"
)

//
// Re-exports from internal/protocol (Modbus protocol semantics).
//

type (
	FunctionCode       = protocol.FunctionCode
	ExceptionCode      = protocol.ExceptionCode
	MEIType            = protocol.MEIType
	RegType            = protocol.RegType
	ExceptionError     = protocol.ExceptionError
	ProtocolError      = protocol.ProtocolError
	ParameterError     = protocol.ParameterError
	ConfigurationError = protocol.ConfigurationError
)

const (
	FCReadCoils              = protocol.FCReadCoils
	FCReadDiscreteInputs     = protocol.FCReadDiscreteInputs
	FCReadHoldingRegisters   = protocol.FCReadHoldingRegisters
	FCReadInputRegisters     = protocol.FCReadInputRegisters
	FCWriteSingleCoil        = protocol.FCWriteSingleCoil
	FCWriteSingleRegister    = protocol.FCWriteSingleRegister
	FCReadExceptionStatus    = protocol.FCReadExceptionStatus
	FCDiagnostics            = protocol.FCDiagnostics
	FCGetCommEventCounters   = protocol.FCGetCommEventCounters
	FCGetCommEventLog        = protocol.FCGetCommEventLog
	FCWriteMultipleCoils     = protocol.FCWriteMultipleCoils
	FCWriteMultipleRegisters = protocol.FCWriteMultipleRegisters
	FCReportServerID         = protocol.FCReportServerID
	FCReadFileRecord         = protocol.FCReadFileRecord
	FCWriteFileRecord        = protocol.FCWriteFileRecord
	FCMaskWriteRegister      = protocol.FCMaskWriteRegister
	FCReadWriteMultipleRegs  = protocol.FCReadWriteMultipleRegs
	FCReadFIFOQueue          = protocol.FCReadFIFOQueue
	FCEncapsulatedInterface  = protocol.FCEncapsulatedInterface
)

const (
	MEIReadDeviceIdentification = protocol.MEIReadDeviceIdentification
	ReadDeviceIDBasic           = protocol.ReadDeviceIDBasic
	ReadDeviceIDRegular         = protocol.ReadDeviceIDRegular
	ReadDeviceIDExtended        = protocol.ReadDeviceIDExtended
	ReadDeviceIDIndividual      = protocol.ReadDeviceIDIndividual
)

const (
	HoldingRegister = protocol.HoldingRegister
	InputRegister   = protocol.InputRegister
)

const (
	PortModbusTCP = protocol.PortModbusTCP
	PortModbusTLS = protocol.PortModbusTLS
)

// Read limits of the Modbus specification: the most coils or discrete inputs
// (FC01, FC02) and the most registers (FC03, FC04) one read request returns.
const (
	MaxReadCoils     = protocol.MaxReadCoils
	MaxReadRegisters = protocol.MaxReadRegisters
)

// Protocol limits (unexported for use by client/server).
const (
	maxReadCoils      = protocol.MaxReadCoils
	maxWriteCoils     = protocol.MaxWriteCoils
	maxReadRegisters  = protocol.MaxReadRegisters
	maxWriteRegisters = protocol.MaxWriteRegisters
	maxRWReadRegs     = protocol.MaxRWReadRegs
	maxRWWriteRegs    = protocol.MaxRWWriteRegs
	maxFIFOCount      = protocol.MaxFIFOCount
	maxFileByteCount  = protocol.MaxFileByteCount
	maxFileReqDataLen = protocol.MaxFileReqDataLen
)

// Exception code constants (unexported; used by tests and exception mapping).
const (
	exIllegalFunction         = protocol.ExIllegalFunction
	exIllegalDataAddress      = protocol.ExIllegalDataAddress
	exIllegalDataValue        = protocol.ExIllegalDataValue
	exServerDeviceFailure     = protocol.ExServerDeviceFailure
	exAcknowledge             = protocol.ExAcknowledge
	exServerDeviceBusy        = protocol.ExServerDeviceBusy
	exMemoryParityError       = protocol.ExMemoryParityError
	exGWPathUnavailable       = protocol.ExGWPathUnavailable
	exGWTargetFailedToRespond = protocol.ExGWTargetFailedToRespond
)

var (
	ErrConfigurationError             = protocol.ErrConfigurationError
	ErrClientNotOpen                  = protocol.ErrClientNotOpen
	ErrFunctionCodeNotAllowed         = protocol.ErrFunctionCodeNotAllowed
	ErrRequestTimedOut                = protocol.ErrRequestTimedOut
	ErrIllegalFunction                = protocol.ErrIllegalFunction
	ErrIllegalDataAddress             = protocol.ErrIllegalDataAddress
	ErrIllegalDataValue               = protocol.ErrIllegalDataValue
	ErrServerDeviceFailure            = protocol.ErrServerDeviceFailure
	ErrAcknowledge                    = protocol.ErrAcknowledge
	ErrServerDeviceBusy               = protocol.ErrServerDeviceBusy
	ErrMemoryParityError              = protocol.ErrMemoryParityError
	ErrGWPathUnavailable              = protocol.ErrGWPathUnavailable
	ErrGWTargetFailedToRespond        = protocol.ErrGWTargetFailedToRespond
	ErrBadCRC                         = protocol.ErrBadCRC
	ErrBadLRC                         = protocol.ErrBadLRC
	ErrShortFrame                     = protocol.ErrShortFrame
	ErrProtocolError                  = protocol.ErrProtocolError
	ErrBadUnitID                      = protocol.ErrBadUnitID
	ErrBadTransactionID               = protocol.ErrBadTransactionID
	ErrUnknownProtocolID              = protocol.ErrUnknownProtocolID
	ErrInvalidMBAPLength              = protocol.ErrInvalidMBAPLength
	ErrUnexpectedParameters           = protocol.ErrUnexpectedParameters
	ErrSunSpecModelChainInvalid       = protocol.ErrSunSpecModelChainInvalid
	ErrSunSpecModelChainLimitExceeded = protocol.ErrSunSpecModelChainLimitExceeded
	// ErrReentrantRequest is the error of a request made on a Client from
	// the client's own transport code while the client waits for that code:
	// from Config.Dialer, a method of a connection it returned, a TLS
	// callback of Config.ConfigureTLS or the signer of TLSClientCert, during
	// a dial or an exchange of the same client. Such a request would wait
	// for the connection its caller is establishing or using; it fails at
	// once instead. The client recognises it when it is made with a context
	// derived from the one the client passed to that code (the Dialer's ctx,
	// or tls.CertificateRequestInfo.Context() in GetClientCertificate). One
	// it cannot recognise waits within its own context, and the request it
	// runs in ends at its own bound (Config.DialTimeout for a dial, the
	// connection's deadline plus 100 ms for a method of the connection) and
	// gives the turn up. Since v1.29.0; from v1.29.0 to v1.31.0 the client
	// also recognised the goroutine it ran that code on, by goroutine ID.
	ErrReentrantRequest = protocol.ErrReentrantRequest
	// ErrOutcomeUnknown is matched (errors.Is) by the error of a request
	// whose write the client abandoned while it was still in flight: a
	// Config.Dialer connection whose Write had not returned within the
	// request's deadline plus 100 ms, or that Close closed while its Write
	// ran. The request also matches ErrRequestTimedOut (or, after Close,
	// ErrClientNotOpen). The client no longer waits for that Write, but it
	// may still be delivered, after the requests that follow: whether the
	// device received it, and when, is unknown. Since v1.31.0.
	ErrOutcomeUnknown = protocol.ErrOutcomeUnknown
)

//
// Delegations to protocol.
//

func KnownFunctionCodes() []FunctionCode {
	return protocol.KnownFunctionCodes()
}

func ParseFunctionCode(b byte) (FunctionCode, error) {
	return protocol.ParseFunctionCode(b)
}

func mapExceptionCodeToError(fc FunctionCode, ec ExceptionCode) error {
	return protocol.MapExceptionCodeToError(fc, ec)
}

func mapErrorToExceptionCode(err error) ExceptionCode {
	return protocol.MapErrorToExceptionCode(err)
}

var (
	newParameterError     = protocol.NewParameterError
	newProtocolError      = protocol.NewProtocolError
	newConfigurationError = protocol.NewConfigurationError
)
