package measure

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// One system snapshot per tick, regardless of the number of workers.
func childPIDs() map[int32][]int32 {
	h, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(h)
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	children := make(map[int32][]int32)
	for err := windows.Process32First(h, &e); err == nil; err = windows.Process32Next(h, &e) {
		parent := int32(e.ParentProcessID)
		children[parent] = append(children[parent], int32(e.ProcessID))
	}
	return children
}
