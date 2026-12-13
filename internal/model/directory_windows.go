package model

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

func fileID(root string, _ os.FileInfo) (string, error) {
	f, err := os.Open(root)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var data windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &data); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x:%x:%x:%x", data.VolumeSerialNumber, data.FileIndexHigh, data.FileIndexLow, data.CreationTime.Nanoseconds()), nil
}
