// SPDX-License-Identifier: MIT

package protocol

// RTURequestLengthVariable: a request whose length the frame does not say (a
// function this library does not serve, or an encapsulated interface other
// than Read Device Identification): it ends at the line's silence (t3.5).
const RTURequestLengthVariable = -1

// RTURequestLength is the length of an RTU request frame (unit, function code,
// data and CRC) from its first bytes: head holds the unit and the function
// code, and as many bytes after them as the function's byte count needs
// (need). Before head is long enough it returns 0 and need; a function whose
// length the frame does not say returns RTURequestLengthVariable.
func RTURequestLength(head []byte) (total, need int) {
	if len(head) < 2 {
		return 0, 2
	}
	switch FunctionCode(head[1]) {
	case FCReadCoils, FCReadDiscreteInputs, FCReadHoldingRegisters, FCReadInputRegisters,
		FCWriteSingleCoil, FCWriteSingleRegister:
		return 8, 2
	case FCDiagnostics:
		// The data of Return Query Data (sub-function 00 00) is "Any" N x 2
		// bytes (Modbus Application Protocol V1.1b3 section 6.8.1): its
		// frame ends at the line's silence. Every other sub-function has
		// two bytes of data.
		if len(head) < 4 {
			return 0, 4
		}
		if head[2] == 0 && head[3] == 0 {
			return RTURequestLengthVariable, 4
		}
		return 8, 4
	case FCReadExceptionStatus, FCGetCommEventCounters, FCGetCommEventLog, FCReportServerID:
		return 4, 2
	case FCMaskWriteRegister:
		return 10, 2
	case FCReadFIFOQueue:
		return 6, 2
	case FCWriteMultipleCoils, FCWriteMultipleRegisters:
		if len(head) < 7 {
			return 0, 7
		}
		return 7 + int(head[6]) + 2, 7
	case FCReadWriteMultipleRegs:
		if len(head) < 11 {
			return 0, 11
		}
		return 11 + int(head[10]) + 2, 11
	case FCReadFileRecord, FCWriteFileRecord:
		if len(head) < 3 {
			return 0, 3
		}
		return 3 + int(head[2]) + 2, 3
	case FCEncapsulatedInterface:
		if len(head) < 3 {
			return 0, 3
		}
		if MEIType(head[2]) == MEIReadDeviceIdentification {
			return 7, 3
		}
	}
	return RTURequestLengthVariable, 2
}
