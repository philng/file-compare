#!/bin/sh
# Builds a small fake video library for the README recordings. Files are
# sparse, so "4 GB" movies take no real disk space. Run from the repo root:
#   sh docs/demo/setup.sh /tmp/filecompare-demo
set -eu
root=${1:-/tmp/filecompare-demo}
rm -rf "$root"
mk() { mkdir -p "$(dirname "$root/$1")"; truncate -s "$2" "$root/$1"; }
mk "Videos/Original/Movies/Arrival (2016).mkv"           9800M
mk "Videos/New/Movies/Arrival (2016).mkv"                2100M
mk "Videos/Original/Movies/Blade Runner (1982).mkv"      7400M
mk "Videos/New/Movies/Blade Runner (1982).mkv"           6900M
mk "Videos/Original/Movies/Paprika (2006).mp4"           4200M
mk "Videos/New/Movies/Paprika (2006).mkv"                 610M
mk "Videos/Original/Movies/The Thing (1982).avi"         2300M
mk "Videos/Original/Shows/Planet Earth/S01E01.mkv"       3100M
mk "Videos/New/Shows/Planet Earth/S01E01.mkv"             880M
mk "Videos/Original/Shows/Planet Earth/S01E02.mkv"       3050M
mk "Videos/New/Shows/Planet Earth/S01E02.mkv"             910M
mk "Videos/Original/Shows/Planet Earth/S01E03.mkv"       2980M
mk "Videos/New/Shows/Planet Earth/S01E03.mkv"            2750M
mk "Videos/Original/Shows/Planet Earth/S01E04.mkv"       3020M
mk "Videos/Original/Shows/Planet Earth/S01E05.mkv"       2990M
mk "Videos/New/Extras/Behind the scenes.mkv"              400M
mkdir -p "$root/config"
# Remembered folders, as after a first run (used by encode.tape).
printf '{"original":"%s","new":"%s","output":"%s"}\n' \
  "$root/Videos/Original" "$root/Videos/New" "$root/Videos/Output" > "$root/config/remembered.json"
echo "$root"
