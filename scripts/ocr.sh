#!/bin/bash
# Makes scanned PDFs searchable. Each gets a <name>-OCR.pdf beside it with the
# same page numbers, leaving the checksummed original alone. Safe to re-run.
# Needs pdftoppm, pdftotext, tesseract, and qpdf, plus eng.traineddata and
# pdf.ttf in runtime/tessdata.
set -eu
vault=$(realpath "${1:-vault}")
jobs=${2:-8}
export TESSDATA_PREFIX="$vault/runtime/tessdata"

ocr_page() {
  OMP_THREAD_LIMIT=1 tesseract "$1" "${1%.jpg}" -l eng --psm 3 -c tessedit_create_pdf=1 -c tessedit_create_txt=0 >/dev/null 2>&1
}
export -f ocr_page

find "$vault/library" -name '*.pdf' ! -name '*-OCR.pdf' -print0 | while IFS= read -r -d '' pdf; do
  out="${pdf%.pdf}-OCR.pdf"
  [ -e "$out" ] && continue
  chars=$(pdftotext -enc UTF-8 "$pdf" - 2>/dev/null | tr -d '[:space:]' | wc -c)
  [ "$chars" -ge 200 ] && continue
  [ "$(head -c 5 "$pdf")" = "%PDF-" ] || { echo "NOT A PDF $pdf"; continue; }
  work=$(mktemp -d)
  echo "OCR $pdf"
  pdftoppm -r 200 -gray -jpeg -jpegopt quality=60 "$pdf" "$work/p" || { rm -rf "$work"; continue; }
  find "$work" -name '*.jpg' -print0 | xargs -0 -P "$jobs" -I{} bash -c 'ocr_page "$1"' _ {} || true
  want=$(find "$work" -name '*.jpg' | wc -l)
  have=$(find "$work" -name '*.pdf' | wc -l)
  if [ "$want" != "$have" ]; then
    echo "  FAILED: $have of $want pages"
  elif qpdf --empty --pages $(find "$work" -name '*.pdf' | sort) -- "$work/out.pdf"; then
    mv "$work/out.pdf" "$out"
    echo "  $(pdftotext "$out" - | wc -w) words, $(du -h "$out" | cut -f1)"
  fi
  rm -rf "$work"
done
