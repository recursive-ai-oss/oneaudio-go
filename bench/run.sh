#!/bin/sh
# Checks every decoder, runs the benchmarks on one CPU and prints the table.
#
#   ./run.sh [-c count] [-t benchtime] [filter...]
#
# A filter is row[/operation], matched as go test -bench matches names; by
# default there is one for each codec. GO sets the go command.
set -eu
cd "$(dirname "$0")"
count=6 time=1s
while getopts c:t: o; do
	case $o in
	c) count=$OPTARG ;;
	t) time=$OPTARG ;;
	*) exit 2 ;;
	esac
done
shift $((OPTIND - 1))
# A run of everything starts afresh; a filtered run replaces only its own log,
# so that a long run can be made in pieces.
if [ $# = 0 ]; then
	rm -rf out
	set -- ^mp3- ^flac- ^vorbis- ^opus- ^aac- ^he-aac-
fi
GO=${GO:-go}
[ -f "${BENCH_DATA:-data}/complete" ] || ./gen.sh "${BENCH_DATA:-data}"
mkdir -p out
status=0
for f; do
	log=out/$(printf %s "$f" | tr -c 'a-zA-Z0-9-' _).log
	$GO test -count=1 -run "^TestCorrect\$/${f%%/*}" -v . >"$log" || status=1
	# The libraries with assembly again, built without it. See README.md.
	plain=${log%.log}.noasm.log
	SIMD_DISABLE=all BENCH_ASM_ONLY=1 $GO test -tags noasm,purego -count=1 \
		-run "^TestCorrect\$/${f%%/*}" -v . >"$plain" || status=1
	# Whole passes in turn, not -count: that would time one decoder -c times
	# before the next, and the two builds minutes apart.
	i=0
	while [ $i -lt "$count" ]; do
		$GO test -count=1 -run '^$' -bench "^BenchmarkAudio\$/$f" -benchtime "$time" \
			-benchmem -cpu 1 -timeout 60m . >>"$log" || status=1
		SIMD_DISABLE=all BENCH_ASM_ONLY=1 $GO test -tags noasm,purego -count=1 -run '^$' \
			-bench "^BenchmarkAudio\$/$f" -benchtime "$time" -benchmem -cpu 1 -timeout 60m . \
			>>"$plain" || status=1
		i=$((i + 1))
	done
done
$GO run ./table out/*.log | tee out/table.txt
if [ $status != 0 ]; then
	echo "A check or a benchmark of this library failed: see out/*.log" >&2
fi
exit $status
