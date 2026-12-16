// Package notify shows a desktop notification, best effort: a Windows
// toast through PowerShell, Notification Center through osascript on
// macOS, notify-send on Linux. Where none of these is available (a
// headless server, say), Send does nothing and says why.
package notify

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
)

// ErrUnavailable is Send's answer where this system has no way to show one.
var ErrUnavailable = errors.New("no desktop notifications here")

// The text goes to the helper in environment variables, never in its
// command line, so no title or file name can be read as a command.
const (
	envTitle = "FILECOMPARE_NOTIFY_TITLE"
	envBody  = "FILECOMPARE_NOTIFY_BODY"
)

// windowsScript shows a toast under Windows PowerShell's own app ID, which
// every Windows 10 and 11 has registered.
const windowsScript = `$ErrorActionPreference = 'Stop'
[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] > $null
$x = [Windows.UI.Notifications.ToastNotificationManager]::GetTemplateContent([Windows.UI.Notifications.ToastTemplateType]::ToastText02)
$t = $x.GetElementsByTagName('text')
$t.Item(0).AppendChild($x.CreateTextNode($env:` + envTitle + `)) > $null
$t.Item(1).AppendChild($x.CreateTextNode($env:` + envBody + `)) > $null
$n = [Windows.UI.Notifications.ToastNotification]::new($x)
[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier('{1AC14E77-02E7-4E5D-B744-2EB1AE5198B7}\WindowsPowerShell\v1.0\powershell.exe').Show($n)`

const macScript = `display notification (system attribute "` + envBody + `") with title (system attribute "` + envTitle + `")`

// Variables so tests can see what would run without showing anything.
var (
	goos     = runtime.GOOS
	lookPath = exec.LookPath
	start    = func(c *exec.Cmd) error {
		if err := c.Start(); err != nil {
			return err
		}
		go func() { _ = c.Wait() }() // don't hold the caller up
		return nil
	}
)

// Command is the program that would show the notification here, or nil.
func Command(title, body string) *exec.Cmd {
	var c *exec.Cmd
	switch goos {
	case "windows":
		p, err := lookPath("powershell.exe")
		if err != nil {
			return nil
		}
		c = exec.Command(p, "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", windowsScript)
	case "darwin":
		p, err := lookPath("osascript")
		if err != nil {
			return nil
		}
		c = exec.Command(p, "-e", macScript)
	default:
		p, err := lookPath("notify-send")
		if err != nil {
			return nil
		}
		// notify-send takes the text as arguments; "--" ends its options.
		c = exec.Command(p, "--app-name=filecompare", "--", title, body)
	}
	c.Env = append(os.Environ(), envTitle+"="+title, envBody+"="+body)
	return c
}

// Send shows a notification without waiting for it.
func Send(title, body string) error {
	c := Command(title, body)
	if c == nil {
		return ErrUnavailable
	}
	return start(c)
}
