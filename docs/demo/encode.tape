# The encode screen: what will be encoded, presets and the quality search.
# Render from the repo root with `mise run demo`.
Output docs/images/encode.gif
Require filecompare
Set Shell bash
Set FontSize 15
Set Width 1400
Set Height 600
Set Padding 16
Set Theme "GitHub Dark"

Hide
Type "export HOME=/tmp/filecompare-demo FILECOMPARE_CONFIG_DIR=/tmp/filecompare-demo/config PS1='$ ' && cd ~ && clear"
Enter
Type "cp config/remembered.json config/settings.json && clear"
Enter
Show

Type "filecompare"
Enter
Sleep 1s
Enter
Sleep 400ms
Enter
Sleep 400ms
Enter
Sleep 2s
Type "e"
Sleep 3s
Screenshot docs/images/encode.png
Type "p"
Sleep 1500ms
Type "p"
Sleep 1500ms
Type "q"
Sleep 500ms
