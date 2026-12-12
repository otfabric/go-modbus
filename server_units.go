// SPDX-License-Identifier: MIT

package modbus

import "fmt"

// UnitIDSet is a set of slave addresses, the units a server is
// (ServerConfig.UnitIDs). It is a value, comparable with ==, so that
// ServerConfig stays comparable; the zero value is the empty set. Build one
// with NewUnitIDSet. Since v1.35.0.
type UnitIDSet struct {
	bits [4]uint64
}

// NewUnitIDSet returns the set of ids. Each is a slave address, 1 to 247
// (MODBUS over Serial Line V1.02, 2.2: 0 is the broadcast address, 248 to 255
// are reserved), given once; anything else is refused with a
// *ConfigurationError for the field UnitIDs.
func NewUnitIDSet(ids ...uint8) (UnitIDSet, error) {
	var s UnitIDSet
	for _, id := range ids {
		if id < 1 || id > 247 {
			return UnitIDSet{}, newConfigurationError("UnitIDs", fmt.Sprintf("unit %d is not a slave address (1 to 247)", id))
		}
		if s.Contains(id) {
			return UnitIDSet{}, newConfigurationError("UnitIDs", fmt.Sprintf("unit %d is given twice", id))
		}
		s.bits[id/64] |= 1 << (id % 64)
	}
	return s, nil
}

// MustUnitIDSet is NewUnitIDSet for ids known to be valid: it panics where
// NewUnitIDSet returns an error.
func MustUnitIDSet(ids ...uint8) UnitIDSet {
	s, err := NewUnitIDSet(ids...)
	if err != nil {
		panic(err)
	}
	return s
}

// Contains reports whether id is in the set.
func (s UnitIDSet) Contains(id uint8) bool {
	return s.bits[id/64]&(1<<(id%64)) != 0
}

// IsEmpty reports whether the set holds no unit.
func (s UnitIDSet) IsEmpty() bool {
	return s == UnitIDSet{}
}

// IDs returns the units of the set in ascending order, in a new slice.
func (s UnitIDSet) IDs() []uint8 {
	var ids []uint8
	for id := 1; id <= 247; id++ {
		if s.Contains(uint8(id)) {
			ids = append(ids, uint8(id))
		}
	}
	return ids
}
