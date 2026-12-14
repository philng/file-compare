# Compare and move: pick folders, preview, dry run, run.
# Render from the repo root with `mise run demo` (needs vhs, ttyd, chromium).
Output docs/images/compare.gif
Require filecompare
Set Shell bash
Set FontSize 15
Set Width 1400
Set Height 600
Set Padding 16
Set Theme "GitHub Dark"
Set TypingSpeed 60ms

Hide
Type "export HOME=/tmp/filecompare-demo FILECOMPARE_CONFIG_DIR=/tmp/filecompare-demo/config PS1='$ ' && cd ~ && clear"
Enter
Show

Type "filecompare"
Sleep 400ms
Enter
Sleep 1s
Type "Videos/Or"
Sleep 300ms
Tab
Sleep 700ms
Enter
Sleep 800ms
Type "Videos/Ne"
Tab
Sleep 600ms
Enter
Sleep 800ms
Type "Videos/Output"
Sleep 600ms
Enter
Sleep 3s
Down
Sleep 400ms
Down
Sleep 400ms
Down
Sleep 1s
Screenshot docs/images/preview.png
Type "r"
Sleep 2s
Type "y"
Sleep 3s
Screenshot docs/images/done.png
Sleep 1s
Type "q"
Sleep 500ms
