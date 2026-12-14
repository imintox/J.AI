//go:build windows

package main

// Using desktop apps without seeing the screen: Windows UI Automation reads the
// buttons, fields, menus and text of a window as a numbered list, the same way the
// browser tools list a web page. Any model can use it, with or without vision.

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

var (
	uUser32   = syscall.NewLazyDLL("user32.dll")
	uDwm      = syscall.NewLazyDLL("dwmapi.dll")
	uEnum     = uUser32.NewProc("EnumWindows")
	uVisible  = uUser32.NewProc("IsWindowVisible")
	uIconic   = uUser32.NewProc("IsIconic")
	uIsWin    = uUser32.NewProc("IsWindow")
	uShow     = uUser32.NewProc("ShowWindow")
	uFore     = uUser32.NewProc("SetForegroundWindow")
	uGetFore  = uUser32.NewProc("GetForegroundWindow")
	uRect     = uUser32.NewProc("GetWindowRect")
	uPid      = uUser32.NewProc("GetWindowThreadProcessId")
	uOwner    = uUser32.NewProc("GetWindow")
	uExStyle  = uUser32.NewProc("GetWindowLongW")
	uAllow    = uUser32.NewProc("AllowSetForegroundWindow")
	uDwmGet   = uDwm.NewProc("DwmGetWindowAttribute")
	uiMu      sync.Mutex
	uiItems   []uiItem
	uiWin     uintptr
	uiWinRect [4]float64 // the window's left, top, width, height as UI Automation saw it
)

type uiItem struct {
	Type, Name, Value, State, ID string
	X, Y                         float64
}

type appWin struct {
	H         uintptr
	Title     string
	Minimized bool
}

// appWindows lists the user's app windows, front to back, leaving out J.AI itself,
// the desktop, tool windows and hidden (cloaked) store-app windows.
func appWindows() []appWin {
	var out []appWin
	me := uint32(os.Getpid())
	cb := syscall.NewCallback(func(h, _ uintptr) uintptr {
		if v, _, _ := uVisible.Call(h); v == 0 {
			return 1
		}
		if o, _, _ := uOwner.Call(h, 4); o != 0 { // GW_OWNER: dialogs are reached through their app
			if t := winTitle(h); t == "" {
				return 1
			}
		}
		var pid uint32
		uPid.Call(h, uintptr(unsafe.Pointer(&pid)))
		if pid == me {
			return 1
		}
		if ex, _, _ := uExStyle.Call(h, ^uintptr(19)); ex&0x80 != 0 { // GWL_EXSTYLE (-20), WS_EX_TOOLWINDOW
			return 1
		}
		var cloaked uint32
		if r, _, _ := uDwmGet.Call(h, 14, uintptr(unsafe.Pointer(&cloaked)), 4); r == 0 && cloaked != 0 {
			return 1
		}
		t := winTitle(h)
		if t == "" || t == "Program Manager" || t == "J.AI" || strings.HasPrefix(t, "J.AI - ") {
			return 1
		}
		ic, _, _ := uIconic.Call(h)
		out = append(out, appWin{h, t, ic != 0})
		return 1
	})
	uEnum.Call(cb, 0)
	if len(out) > 30 {
		out = out[:30]
	}
	return out
}

// pickWindow finds the window a title points to, or the front-most app window.
func pickWindow(title string) (appWin, error) {
	ws := appWindows()
	if len(ws) == 0 {
		return appWin{}, errors.New("no app windows are open. Use open_app to start one")
	}
	if title = strings.ToLower(strings.TrimSpace(title)); title != "" {
		for _, w := range ws {
			if strings.ToLower(w.Title) == title {
				return w, nil
			}
		}
		for _, w := range ws {
			if strings.Contains(strings.ToLower(w.Title), title) {
				return w, nil
			}
		}
		return appWin{}, fmt.Errorf("no open window matches %q. Open windows: %s", title, winNames(ws))
	}
	for _, w := range ws {
		if !w.Minimized {
			return w, nil
		}
	}
	return ws[0], nil
}

func winNames(ws []appWin) string {
	var n []string
	for _, w := range ws {
		n = append(n, `"`+w.Title+`"`)
	}
	return strings.Join(n, ", ")
}

// bringToFront restores a minimised window and makes it the active one.
func bringToFront(h uintptr) {
	uAllow.Call(^uintptr(0))
	if ic, _, _ := uIconic.Call(h); ic != 0 {
		uShow.Call(h, 9) // SW_RESTORE
	}
	if fg, _, _ := uGetFore.Call(); fg != h {
		uFore.Call(h)
		time.Sleep(200 * time.Millisecond)
	}
}

// psRun runs a PowerShell script passed as an encoded command (so quotes survive),
// with extra environment values. On a timeout it returns what was printed so far.
func psRun(script string, env []string, timeout time.Duration) (string, error) {
	return psRunIn(script, env, "", timeout)
}

const uiaHead = `$ErrorActionPreference='SilentlyContinue'
Add-Type -AssemblyName UIAutomationClient,UIAutomationTypes
$A=[System.Windows.Automation.AutomationElement]
$T=[char]9
function cl($s,$n){ if(-not $s){return ''}; $s=([string]$s) -replace '[\t\r\n]+',' '; if($s.Length -gt $n){$s=$s.Substring(0,$n)+'...'}; $s }
$w=$A::FromHandle([IntPtr][long]$env:JAI_HWND)
if(-not $w){'ERR'; exit}
`

const uiaReadPS = uiaHead + `$wr=$w.Current.BoundingRectangle
'WIN'+$T+$wr.Left+$T+$wr.Top+$T+$wr.Width+$T+$wr.Height
$W=[System.Windows.Automation.TreeWalker]::ControlViewWalker
$VP=[System.Windows.Automation.ValuePattern]::Pattern
$TP=[System.Windows.Automation.TogglePattern]::Pattern
$SP=[System.Windows.Automation.SelectionItemPattern]::Pattern
$max=[int]$env:JAI_MAX; $script:n=0; $script:seen=0; $script:last=''
$inter='Edit','Button','CheckBox','ComboBox','ListItem','MenuItem','TabItem','Hyperlink','RadioButton','SplitButton','TreeItem','Slider','Spinner','DataItem','Document'
function walk($e,$d){
  $c=$null; try{$c=$W.GetFirstChild($e)}catch{}
  while($c -ne $null -and $script:n -lt $max -and $script:seen -lt 5000){
    $script:seen++
    try{
      $cur=$c.Current
      if(-not $cur.IsOffscreen){
        $ct=$cur.ControlType.ProgrammaticName.Substring(12)
        $nm=cl $cur.Name 160; $val=''; $st=''; $p=$null
        if($c.TryGetCurrentPattern($VP,[ref]$p)){$val=cl $p.Current.Value 400; if($p.Current.IsReadOnly -and $ct -eq 'Edit'){$st='read-only'}}
        $p=$null; if($c.TryGetCurrentPattern($TP,[ref]$p)){$st=[string]$p.Current.ToggleState}
        $p=$null; if($c.TryGetCurrentPattern($SP,[ref]$p)){ if($p.Current.IsSelected){$st=($st+' selected').Trim()} }
        if(-not $cur.IsEnabled){$st=($st+' disabled').Trim()}
        $r=$cur.BoundingRectangle
        $keep=($nm -or $val -or ($inter -contains $ct)) -and (-not $r.IsEmpty) -and $r.Width -gt 1 -and $r.Height -gt 1
        if($keep -and $ct -eq 'Text' -and $nm -eq $script:last){$keep=$false}
        if($keep){
          $script:n++; $script:last=$nm
          ''+$script:n+$T+$ct+$T+$nm+$T+$val+$T+$st+$T+[int]($r.Left+$r.Width/2)+$T+[int]($r.Top+$r.Height/2)+$T+(cl $cur.AutomationId 120)
        }
        if($d -lt 40){walk $c ($d+1)}
      }
    }catch{}
    try{$c=$W.GetNextSibling($c)}catch{$c=$null}
  }
}
walk $w 0
`

const uiaActPS = uiaHead + `$ctn=$env:JAI_CT; $ct=[System.Windows.Automation.ControlType]::$ctn
$cond=New-Object System.Windows.Automation.PropertyCondition($A::ControlTypeProperty,$ct)
if($env:JAI_AID){ $c2=New-Object System.Windows.Automation.PropertyCondition($A::AutomationIdProperty,$env:JAI_AID); $cond=New-Object System.Windows.Automation.AndCondition($cond,$c2) }
$x=[double]$env:JAI_X; $y=[double]$env:JAI_Y; $best=$null; $bd=1e9
foreach($e in $w.FindAll([System.Windows.Automation.TreeScope]::Descendants,$cond)){
  try{
    $cur=$e.Current; if($cur.IsOffscreen){continue}
    $r=$cur.BoundingRectangle; $d=[Math]::Abs($r.Left+$r.Width/2-$x)+[Math]::Abs($r.Top+$r.Height/2-$y)
    if($env:JAI_NAME -and -not ((cl $cur.Name 160) -eq $env:JAI_NAME)){$d+=400}
    if($d -lt $bd){$bd=$d;$best=$e}
  }catch{}
}
if(-not $best -or $bd -gt 300){'GONE'; exit}
$r=$best.Current.BoundingRectangle
'AT'+$T+[int]($r.Left+$r.Width/2)+$T+[int]($r.Top+$r.Height/2)
$p=$null
switch($env:JAI_DO){
  'click' {
    if($best.TryGetCurrentPattern([System.Windows.Automation.InvokePattern]::Pattern,[ref]$p)){ $th=New-Object System.Threading.Thread([System.Delegate]::CreateDelegate([System.Threading.ThreadStart],$p,'Invoke')); $th.IsBackground=$true; $th.Start(); [void]$th.Join(4000); 'OK' }
    elseif($best.TryGetCurrentPattern([System.Windows.Automation.TogglePattern]::Pattern,[ref]$p)){$p.Toggle(); 'OK'}
    elseif($best.TryGetCurrentPattern([System.Windows.Automation.SelectionItemPattern]::Pattern,[ref]$p)){$p.Select(); 'OK'}
    elseif($best.TryGetCurrentPattern([System.Windows.Automation.ExpandCollapsePattern]::Pattern,[ref]$p)){ if($p.Current.ExpandCollapseState -eq 'Collapsed'){$p.Expand()}else{$p.Collapse()}; 'OK'}
    else{'MOUSE'}
  }
  'type' {
    try{$best.SetFocus()}catch{}
    if($best.TryGetCurrentPattern([System.Windows.Automation.ValuePattern]::Pattern,[ref]$p) -and -not $p.Current.IsReadOnly){
      $t=[Console]::In.ReadToEnd(); if($env:JAI_APPEND){$t=$p.Current.Value+$t}; $p.SetValue($t); 'OK'
    } else {'KEYS'}
  }
  default {'MOUSE'}
}
`

const openAppPS = `$ErrorActionPreference='SilentlyContinue'
$T=[char]9
$q=$env:JAI_Q.Trim(); $e=[System.Management.Automation.WildcardPattern]::Escape($q)
$apps=@(Get-StartApps)
$m=$apps | Where-Object {$_.Name -eq $q} | Select-Object -First 1
if(-not $m){$m=$apps | Where-Object {$_.Name -like "$e*"} | Sort-Object {$_.Name.Length} | Select-Object -First 1}
if(-not $m){$m=$apps | Where-Object {$_.Name -like "*$e*"} | Sort-Object {$_.Name.Length} | Select-Object -First 1}
if(-not $m){$ws=@($q -split '\s+' | Where-Object {$_}); $m=$apps | Where-Object {$n=$_.Name; @($ws | Where-Object {$n -like ('*'+[System.Management.Automation.WildcardPattern]::Escape($_)+'*')}).Count -eq $ws.Count} | Select-Object -First 1}
if($m){ Start-Process ('shell:AppsFolder\'+$m.AppID); 'OPENED'+$T+$m.Name; exit }
try{ Start-Process $q -ErrorAction Stop; 'OPENED'+$T+$q; exit }catch{}
$f=$q.Substring(0,[Math]::Min(3,$q.Length))
'NONE'+$T+((@($apps | Where-Object {$_.Name -like ('*'+[System.Management.Automation.WildcardPattern]::Escape($f)+'*')} | Select-Object -First 15).Name) -join ', ')
`

// openApp starts a program by the name it has in the Start menu (or a command such
// as notepad, or a settings link such as ms-settings:display), waits for its window
// and returns what is in it.
func openApp(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("say which app to open")
	}
	before := map[uintptr]bool{}
	for _, w := range appWindows() {
		before[w.H] = true
	}
	out, err := psRun(openAppPS, []string{"JAI_Q=" + name}, 25*time.Second)
	if err != nil && !strings.Contains(out, "OPENED") {
		return "", fmt.Errorf("could not open %s: %v", name, err)
	}
	f := strings.Split(lastLine(out), "\t")
	if f[0] != "OPENED" || len(f) < 2 {
		hint := ""
		if len(f) > 1 && f[1] != "" {
			hint = " Similar apps: " + f[1] + "."
		}
		return "", fmt.Errorf("no app called %q was found.%s", name, hint)
	}
	// Wait up to 10 seconds for a new window, then read it.
	for i := 0; i < 20; i++ {
		time.Sleep(500 * time.Millisecond)
		for _, w := range appWindows() {
			if !before[w.H] {
				time.Sleep(700 * time.Millisecond) // let it draw its controls
				r, err := uiRead(w)
				if err != nil {
					return fmt.Sprintf("Opened %s.", f[1]), nil
				}
				return fmt.Sprintf("Opened %s.\n\n%s", f[1], r), nil
			}
		}
	}
	return fmt.Sprintf("Opened %s. If it was already open its window may just have come to the front: call pc_read to see it.", f[1]), nil
}

func lastLine(s string) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(l[len(l)-1])
}

// pcWindows lists the open windows or brings one to the front, minimises or maximises it.
func pcWindows(action, title string) (string, error) {
	switch action {
	case "", "list":
		ws := appWindows()
		if len(ws) == 0 {
			return "No app windows are open.", nil
		}
		var b strings.Builder
		b.WriteString("Open windows, front to back:\n")
		for _, w := range ws {
			b.WriteString("- " + w.Title)
			if w.Minimized {
				b.WriteString(" (minimised)")
			}
			b.WriteString("\n")
		}
		return b.String(), nil
	case "focus", "minimize", "maximize":
		if strings.TrimSpace(title) == "" {
			return "", errors.New("say which window (part of its title)")
		}
		w, err := pickWindow(title)
		if err != nil {
			return "", err
		}
		switch action {
		case "focus":
			bringToFront(w.H)
			r, err := uiRead(w)
			if err != nil {
				return "Brought \"" + w.Title + "\" to the front.", nil
			}
			return "Brought \"" + w.Title + "\" to the front.\n\n" + r, nil
		case "minimize":
			uShow.Call(w.H, 6)
			return "Minimised \"" + w.Title + "\".", nil
		default:
			uShow.Call(w.H, 3)
			return "Maximised \"" + w.Title + "\".", nil
		}
	}
	return "", errors.New("action must be list, focus, minimize or maximize")
}

// pcRead lists the controls and text of a window as numbered items.
func pcRead(title string) (string, error) {
	w, err := pickWindow(title)
	if err != nil {
		return "", err
	}
	if w.Minimized {
		bringToFront(w.H)
	}
	return uiRead(w)
}

func uiRead(w appWin) (string, error) {
	out, err := psRun(uiaReadPS, []string{fmt.Sprintf("JAI_HWND=%d", w.H), "JAI_MAX=220"}, 30*time.Second)
	if err != nil && out == "" {
		if errors.Is(err, context.DeadlineExceeded) {
			return "", fmt.Errorf("reading %q took too long", w.Title)
		}
		return "", fmt.Errorf("could not read %q: %v", w.Title, err)
	}
	var items []uiItem
	var rect [4]float64
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(strings.TrimRight(line, "\r"), "\t")
		if f[0] == "WIN" && len(f) >= 5 {
			for i := 0; i < 4; i++ {
				rect[i], _ = strconv.ParseFloat(f[i+1], 64)
			}
			continue
		}
		if len(f) < 8 {
			continue
		}
		x, _ := strconv.ParseFloat(f[5], 64)
		y, _ := strconv.ParseFloat(f[6], 64)
		items = append(items, uiItem{Type: f[1], Name: f[2], Value: f[3], State: f[4], X: x, Y: y, ID: f[7]})
	}
	if strings.HasPrefix(out, "ERR") {
		return "", fmt.Errorf("the window %q has closed", w.Title)
	}
	uiMu.Lock()
	uiItems, uiWin, uiWinRect = items, w.H, rect
	uiMu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "Window: %q\n", w.Title)
	if len(items) == 0 {
		b.WriteString("This app shares no controls with Windows (some games and custom apps don't). ")
		if pcSupported {
			b.WriteString("Use the keyboard (pc_key, pc_type), or a screenshot if you can see images.")
		}
		return b.String(), nil
	}
	for i, it := range items {
		fmt.Fprintf(&b, "[%d] %s", i+1, it.Type)
		if it.Name != "" {
			fmt.Fprintf(&b, " %q", it.Name)
		}
		if it.Value != "" && it.Value != it.Name {
			fmt.Fprintf(&b, " = %q", it.Value)
		}
		if it.State != "" {
			b.WriteString(" (" + it.State + ")")
		}
		b.WriteString("\n")
	}
	if len(items) >= 220 {
		b.WriteString("…the window has more; scroll it or read a smaller window.\n")
	}
	b.WriteString("Use pc_act with an item number to click it or type into it.")
	return b.String(), nil
}

var ctRe = regexp.MustCompile(`^[A-Za-z]+$`)

// pcAct clicks or types into an item from the latest pc_read, then reads the window again.
func pcAct(n int, action, text string, submit bool) (string, error) {
	uiMu.Lock()
	items, h, rect := uiItems, uiWin, uiWinRect
	uiMu.Unlock()
	if len(items) == 0 {
		return "", errors.New("call pc_read first to get the numbered list")
	}
	if n < 1 || n > len(items) {
		return "", fmt.Errorf("there is no item %d; the list has %d", n, len(items))
	}
	if ok, _, _ := uIsWin.Call(h); ok == 0 {
		return "", errors.New("that window has closed. Call pc_read again")
	}
	it := items[n-1]
	if !ctRe.MatchString(it.Type) {
		return "", errors.New("that item can't be used")
	}
	switch action {
	case "", "click":
		action = "click"
	case "double_click", "right_click", "type", "append":
	default:
		return "", errors.New("action must be click, double_click, right_click, type or append")
	}
	if (action == "type" || action == "append") && text == "" && !submit {
		return "", errors.New("give the text to type")
	}
	do := map[string]string{"click": "click", "double_click": "mouse", "right_click": "mouse", "type": "type", "append": "type"}[action]
	env := []string{fmt.Sprintf("JAI_HWND=%d", h), "JAI_CT=" + it.Type, "JAI_AID=" + it.ID, "JAI_NAME=" + it.Name,
		fmt.Sprintf("JAI_X=%g", it.X), fmt.Sprintf("JAI_Y=%g", it.Y), "JAI_DO=" + do}
	if action == "append" {
		env = append(env, "JAI_APPEND=1")
	}
	out, err := psRunIn(uiaActPS, env, text, 12*time.Second)
	if strings.Contains(out, "GONE") {
		return "", errors.New("that item is no longer there (the window changed). Call pc_read again")
	}
	if strings.HasPrefix(out, "ERR") {
		return "", errors.New("that window has closed. Call pc_read again")
	}
	if err != nil && !strings.Contains(out, "OK") && !strings.Contains(out, "MOUSE") && !strings.Contains(out, "KEYS") {
		return "", fmt.Errorf("could not use item %d: %v", n, err)
	}
	ux, uy := it.X, it.Y
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Split(strings.TrimSpace(l), "\t"); f[0] == "AT" && len(f) == 3 {
			ux, _ = strconv.ParseFloat(f[1], 64)
			uy, _ = strconv.ParseFloat(f[2], 64)
		}
	}
	label := it.Type
	if it.Name != "" {
		label += fmt.Sprintf(" %q", it.Name)
	}
	var done string
	switch {
	case strings.Contains(out, "MOUSE"):
		bringToFront(h)
		x, y := toPhysical(h, rect, ux, uy)
		btn := "left"
		if action == "right_click" {
			btn = "right"
		}
		if err := pcClick(x, y, btn, action == "double_click"); err != nil {
			return "", err
		}
		done = map[string]string{"click": "Clicked", "double_click": "Double-clicked", "right_click": "Right-clicked"}[action] + " " + label + "."
	case strings.Contains(out, "KEYS"):
		bringToFront(h)
		x, y := toPhysical(h, rect, ux, uy)
		pcClick(x, y, "left", false)
		time.Sleep(120 * time.Millisecond)
		if action == "type" {
			pcKey("ctrl+a")
		} else {
			pcKey("ctrl+end")
		}
		if err := pcType(text); err != nil {
			return "", err
		}
		done = fmt.Sprintf("Typed %d characters into %s.", len([]rune(text)), label)
	default:
		if do == "type" {
			done = fmt.Sprintf("Typed %d characters into %s.", len([]rune(text)), label)
		} else {
			done = "Clicked " + label + "."
		}
	}
	if submit {
		bringToFront(h)
		pcKey("enter")
		done += " Pressed Enter."
	}
	time.Sleep(700 * time.Millisecond)
	w, err := pickWindow("")
	if err != nil {
		return done, nil
	}
	if ok, _, _ := uIsWin.Call(h); ok != 0 && w.H != h {
		// A dialog or new window opened in front: read that one instead.
		done += fmt.Sprintf(" A window titled %q is now in front.", w.Title)
	}
	r, err := uiRead(w)
	if err != nil {
		return done, nil
	}
	return done + "\n\nNow:\n" + r, nil
}

// toPhysical turns UI Automation coordinates into real screen pixels, using the
// window's size as both this process and PowerShell see it (they can differ in scaling).
func toPhysical(h uintptr, uia [4]float64, x, y float64) (int, int) {
	var r struct{ L, T, R, B int32 }
	uRect.Call(h, uintptr(unsafe.Pointer(&r)))
	if uia[2] <= 0 || uia[3] <= 0 || r.R <= r.L {
		return int(x), int(y)
	}
	sx := float64(r.R-r.L) / uia[2]
	sy := float64(r.B-r.T) / uia[3]
	return int(float64(r.L) + (x-uia[0])*sx), int(float64(r.T) + (y-uia[1])*sy)
}

// psRunIn is psRun with text passed on standard input (for typing, so it never
// touches the command line or the environment).
func psRunIn(script string, env []string, stdin string, timeout time.Duration) (string, error) {
	u := utf16.Encode([]rune("$ProgressPreference='SilentlyContinue';[Console]::OutputEncoding=[Text.Encoding]::UTF8;[Console]::InputEncoding=[Text.Encoding]::UTF8;" + script))
	b := make([]byte, len(u)*2)
	for i, v := range u {
		b[i*2], b[i*2+1] = byte(v), byte(v>>8)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	c := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-EncodedCommand", base64.StdEncoding.EncodeToString(b))
	hide(c)
	c.Env = append(os.Environ(), env...)
	c.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	c.Stdout = &out
	err := c.Run()
	if ctx.Err() != nil {
		err = context.DeadlineExceeded
	}
	return strings.TrimRight(out.String(), "\r\n"), err
}
