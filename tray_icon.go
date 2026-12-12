package main

import (
	"encoding/binary"
)

func makeTrayIcon() []byte {
	const size = 16
	const headerSize = 40
	const pixelBytes = size * size * 4
	const maskBytes = size * 4
	const imageBytes = headerSize + pixelBytes + maskBytes

	icon := make([]byte, 6+16+imageBytes)
	icon[2] = 1
	icon[4] = 1
	icon[6] = size
	icon[7] = size
	binary.LittleEndian.PutUint16(icon[10:12], 1)
	binary.LittleEndian.PutUint16(icon[12:14], 32)
	binary.LittleEndian.PutUint32(icon[14:18], imageBytes)
	binary.LittleEndian.PutUint32(icon[18:22], 22)

	bitmap := icon[22:]
	binary.LittleEndian.PutUint32(bitmap[0:4], headerSize)
	binary.LittleEndian.PutUint32(bitmap[4:8], size)
	binary.LittleEndian.PutUint32(bitmap[8:12], size*2)
	binary.LittleEndian.PutUint16(bitmap[12:14], 1)
	binary.LittleEndian.PutUint16(bitmap[14:16], 32)
	binary.LittleEndian.PutUint32(bitmap[20:24], pixelBytes)

	pixelOffset := headerSize
	maskOffset := headerSize + pixelBytes
	for row := 0; row < size; row++ {
		y := size - row - 1
		for x := 0; x < size; x++ {
			inside := (x-8)*(x-8)+(y-8)*(y-8) <= 49
			white := (y == 6 && x >= 5 && x <= 11) || (x == 11 && y >= 5 && y <= 7) ||
				(y == 10 && x >= 4 && x <= 10) || (x == 4 && y >= 9 && y <= 11)
			pixel := pixelOffset + (row*size+x)*4
			if inside {
				bitmap[pixel+3] = 255
				if white {
					bitmap[pixel] = 255
					bitmap[pixel+1] = 255
					bitmap[pixel+2] = 255
				} else {
					bitmap[pixel] = 209
					bitmap[pixel+1] = 105
					bitmap[pixel+2] = 27
				}
			} else {
				maskRow := maskOffset + row*4
				bitmap[maskRow+x/8] |= 1 << (7 - uint(x%8))
			}
		}
	}
	return icon
}
