// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

// Package elfstub writes the smallest files debug/elf reads as Linux
// executables, for tests that upload binaries without running them.
package elfstub

import (
	"debug/elf"
	"encoding/binary"
	"fmt"
)

var machines = map[string]elf.Machine{
	"amd64": elf.EM_X86_64,
	"arm64": elf.EM_AARCH64,
	"386":   elf.EM_386,
}

// Linux returns a 64-bit little-endian ELF executable header for the Go
// architecture arch (amd64, arm64; 386 for a machine no server runs),
// followed by payload so that stubs can differ in content and digest.
func Linux(arch, payload string) []byte {
	machine, ok := machines[arch]
	if !ok {
		panic(fmt.Sprintf("elfstub: unknown architecture %q", arch))
	}
	header := make([]byte, 64)
	copy(header, elf.ELFMAG)
	header[elf.EI_CLASS] = byte(elf.ELFCLASS64)
	header[elf.EI_DATA] = byte(elf.ELFDATA2LSB)
	header[elf.EI_VERSION] = byte(elf.EV_CURRENT)
	header[elf.EI_OSABI] = byte(elf.ELFOSABI_NONE)
	le := binary.LittleEndian
	le.PutUint16(header[16:], uint16(elf.ET_EXEC))
	le.PutUint16(header[18:], uint16(machine))
	le.PutUint32(header[20:], uint32(elf.EV_CURRENT))
	le.PutUint16(header[52:], 64) // e_ehsize
	le.PutUint16(header[54:], 56) // e_phentsize
	le.PutUint16(header[58:], 64) // e_shentsize
	return append(header, payload...)
}
