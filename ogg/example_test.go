package ogg_test

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"

	"recursiveai.org/go/oneaudio/ogg"
)

// Read the packets of every logical stream in a file.
func ExampleReader() {
	f, err := os.Open("audio.ogg")
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	r := ogg.NewReader(f)
	streams := map[uint32]*ogg.Assembler{}
	var page ogg.Page
	for {
		err := r.Next(&page)
		if err == io.EOF {
			break
		}
		if errors.Is(err, ogg.ErrFormat) {
			continue // damage: the next call goes on after it
		}
		if err != nil {
			log.Fatal(err)
		}
		a := streams[page.Serial]
		if a == nil {
			a = new(ogg.Assembler) // bound len(streams) for untrusted input
			streams[page.Serial] = a
		}
		if _, err := a.Add(&page); err != nil {
			log.Print(err) // a packet was dropped; the others still follow
		}
		for {
			packet, ok := a.Next()
			if !ok {
				break
			}
			fmt.Println(page.Serial, len(packet))
		}
	}
}
