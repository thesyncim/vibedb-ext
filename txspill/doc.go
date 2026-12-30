// Package txspill provides bounded-memory, file-backed transaction write sets,
// heap-backed write sets, sorted stage apply ordering, external merge sorting,
// and FIFO record spooling.
//
// All platform-specific virtual-memory operations live in build-tagged files:
//   - spill_unix.go: shared mmap pool with anonymous zero-page retirement
//   - spill_trim_darwin.go / spill_trim_unix.go: resident-page trimming
//   - spill_alloc_linux.go / spill_alloc_other.go: hole preallocation
//   - spill_punch_darwin.go / spill_punch_linux.go / spill_punch_other.go: hole punching
//   - spill_other.go: non-unix fallback stubs
package txspill
