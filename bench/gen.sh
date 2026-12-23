#!/bin/sh
# Makes the benchmark inputs in data/ (or $1) with ffmpeg, from synthetic
# sound, and ffmpeg's own decode of each, which the correctness test compares
# every decoder against. The HE-AAC inputs are two ISO/IEC 14496-26
# conformance streams and their reference output, fetched from ISO.
set -eu
D=${1:-$(dirname "$0")/data}
mkdir -p "$D"
cd "$D"
ff() { ffmpeg -nostdin -v error -y -threads 1 "$@"; }

# A minute of "music": chords that change, decaying beats, a noise floor, and
# channels that differ, so that no codec has an easy time of it.
L='0.16*sin(2*PI*220*(1+floor(mod(t,8)/2)/4)*t)+0.10*sin(2*PI*660*(1+floor(mod(t,6)/2)/3)*t)+0.06*sin(2*PI*1763*t+3*sin(2*PI*5*t))+0.30*(random(0)-0.5)*exp(-18*mod(t,0.5))+0.02*(random(1)-0.5)'
R='0.16*sin(2*PI*331*(1+floor(mod(t,8)/2)/4)*t)+0.10*sin(2*PI*495*(1+floor(mod(t,6)/2)/3)*t)+0.05*sin(2*PI*3121*t)*sin(2*PI*0.7*t)+0.30*(random(2)-0.5)*exp(-25*mod(t+0.25,0.75))+0.02*(random(3)-0.5)'
ff -f lavfi -i "aevalsrc=exprs='$L|$R':sample_rate=44100:duration=60" -c:a pcm_s32le music44.wav
ff -f lavfi -i "aevalsrc=exprs='$L|$R':sample_rate=48000:duration=60" -c:a pcm_s32le music48.wav

# Speech from the flite synthesiser built into ffmpeg.
T='The quick brown fox jumps over the lazy dog. Speech is not music: it has pauses, hisses and plosives, and its pitch moves all the time. How well does each decoder cope with a long sentence like this one?'
ff -f lavfi -i "flite=text='$(echo "$T" | tr ":'" '  ')':voice=slt" -ar 48000 -c:a pcm_s16le sentence.wav
ff -stream_loop -1 -i sentence.wav -t 60 -c:a pcm_s16le speech.wav

ff -i music44.wav -c:a libmp3lame -b:a 128k mp3-128.mp3
ff -i music44.wav -c:a libmp3lame -b:a 320k mp3-320.mp3
ff -i music44.wav -c:a libmp3lame -q:a 2 mp3-vbr.mp3
ff -i music44.wav -c:a flac -sample_fmt s16 flac-16.flac
ff -i music48.wav -c:a flac -sample_fmt s32 -bits_per_raw_sample 24 flac-24.flac
ff -i music44.wav -c:a libvorbis -q:a 5 vorbis-q5.ogg
ff -i music48.wav -c:a libopus -b:a 128k opus-music.opus
ff -i music48.wav -c:a libopus -b:a 256k opus-music-256.opus
ff -i music48.wav -c:a libopus -b:a 510k opus-music-510.opus
ff -i speech.wav -ac 1 -c:a libopus -application voip -b:a 24k opus-speech.opus
# The same speech at a rate at which the encoder codes it in hybrid mode.
ff -i speech.wav -ac 1 -c:a libopus -application voip -b:a 32k opus-hybrid.opus
# Without perceptual noise substitution, whose noise differs between decoders,
# so that decoders can be compared sample by sample.
ff -i music44.wav -c:a aac -b:a 128k -aac_pns 0 -f adts aac-lc-128.aac
ff -i music48.wav -c:a aac -b:a 256k -aac_pns 0 -f adts aac-lc-256.aac

ISO=https://standards.iso.org/ittf/PubliclyAvailableStandards/ISO_IEC_14496-26_2010_Bitstreams/DVD1/mpeg4audio-conformance
fetch() {
	[ -f "$(basename "$1")" ] || curl -fsSL --max-time 300 -o "$(basename "$1")" "$ISO/$1"
	echo "$2  $(basename "$1")" | sha256sum -c --quiet
}
fetch compressedMp4/al_sbr_gh_48_2.mp4 58e43a780b79c2a569790ca3beee843622966c3a5ce96ecff110750987e21c62
fetch compressedMp4/al_sbr_ps_06.mp4 42d273c6260d2541d07e297257aa3238ebbcc1cb9eac5cf71bbfba69a6238132
fetch referencesWav/add-opt/al_sbr_hq_gh_48_2.wav aa735e8e102c6b3d227c56a54c5b07510c9c1ef7ee446f3dfc30b3231b72fabb
fetch referencesWav/add-opt/al_sbr_ps_06_bl.wav 60fd0cc32fea74d1881e166f70fada4ded6f44c07f2774690541ad9fb3ef329e

# The reference decodes.
for f in *.mp3 *.flac *.ogg aac-*.aac; do ff -i "$f" -f f32le "${f%.*}.f32"; done
for f in *.opus; do ff -c:a libopus -i "$f" -f f32le "${f%.opus}.f32"; done
# The HE-AAC streams, as ADTS, and ISO's own reference output in place of
# ffmpeg's. They are not repeated to a minute: decoders disagree about what
# follows the join of a repeated stream.
ff -i al_sbr_gh_48_2.mp4 -c:a copy -f adts he-aac.aac
ff -i al_sbr_ps_06.mp4 -c:a copy -f adts he-aac-v2.aac
ff -i al_sbr_hq_gh_48_2.wav -f f32le he-aac.f32
ff -i al_sbr_ps_06_bl.wav -f f32le he-aac-v2.f32
# Where each packet lies, for the packet benchmarks. Ogg packets are found by
# the benchmarks themselves.
for f in *.mp3 *.flac *.aac; do
	ffprobe -v error -show_entries packet=pos,size -of csv=p=0 "$f" >"${f%.*}.pkts"
done
rm -f music44.wav music48.wav sentence.wav speech.wav
echo done >complete
