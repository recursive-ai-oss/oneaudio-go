// Package ogg reads the Ogg container (RFC 3533): pages, and the packets of a
// logical stream that pages carry.
//
// Reader gives pages, checked by their CRC and found again after damage.
// Multiplexed streams arrive interleaved, told apart by their serial numbers;
// an Assembler per stream turns its pages into packets. Chained streams follow
// one another: the pages that start a later link have BOS set.
//
// Granule positions count in units the codec in the stream defines. Audio files
// are opened, seeked and played through oneaudio.Open.
package ogg
