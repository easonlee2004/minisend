package main

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"minisend/app/windows/internal/desktop"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
	"golang.org/x/sys/windows"
)

//go:embed all:ui/dist
var assets embed.FS

//go:embed icon.png
var appIcon []byte

type Bridge struct {
	c           *desktop.Controller
	app         *application.App
	ns          *notifications.NotificationService
	main, popup *application.WebviewWindow
	release     *time.Timer
	w, h, x, y  int
	max         bool
	quitting    atomic.Bool
}

func (b *Bridge) Snapshot() desktop.State            { return b.c.Snapshot() }
func (b *Bridge) Refresh()                           { b.c.Refresh() }
func (b *Bridge) Connect(addr string) error          { return b.c.Connect(addr) }
func (b *Bridge) Configure(cfg desktop.Config) error { return b.c.Configure(cfg) }
func (b *Bridge) Select(key string)                  { b.c.Select(key) }
func (b *Bridge) Remove(paths []string)              { b.c.Remove(paths) }
func (b *Bridge) Send(key string) error              { return b.c.Send(key) }
func (b *Bridge) Decide(id string, ids []string, dir, policy string) error {
	return b.c.Decide(id, ids, dir, policy)
}
func (b *Bridge) Retry(id string, unknown bool) error        { return b.c.Retry(id, unknown) }
func (b *Bridge) Dequeue(id string, restore bool) error      { return b.c.Dequeue(id, restore) }
func (b *Bridge) DismissTask(id string)                      { b.c.DismissTask(id) }
func (b *Bridge) Cancel(id string)                           { b.c.Cancel(id) }
func (b *Bridge) Clear(index int, when string) error         { return b.c.Clear(index, when) }
func (b *Bridge) Dismiss()                                   { b.c.Problem(nil) }
func (b *Bridge) Conflicts(id, dir string) ([]string, error) { return b.c.Conflicts(id, dir) }
func (b *Bridge) OpenOffer(id string)                        { application.InvokeAsync(func() { b.openOffer(id) }) }
func (b *Bridge) Folder() (string, error) {
	return b.app.Dialog.OpenFile().CanChooseFiles(false).CanChooseDirectories(true).PromptForSingleSelection()
}
func (b *Bridge) Pick(folder bool) error {
	var paths []string
	if folder {
		p, err := b.Folder()
		if err != nil || p == "" {
			return err
		}
		paths = []string{p}
	} else {
		var err error
		paths, err = b.app.Dialog.OpenFile().CanChooseFiles(true).PromptForMultipleSelection()
		if err != nil {
			return err
		}
	}
	return b.c.Add(paths, "")
}
func (b *Bridge) Preview(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	mime := map[string]string{".png": "png", ".jpg": "jpeg", ".jpeg": "jpeg", ".webp": "webp"}[ext]
	if mime == "" {
		return ""
	}
	for _, it := range b.c.Snapshot().Items {
		if it.Path == path && it.Size <= 4<<20 {
			file, err := os.Open(path)
			if err != nil {
				return ""
			}
			defer file.Close()
			data, err := io.ReadAll(io.LimitReader(file, (4<<20)+1))
			if err == nil && len(data) <= 4<<20 {
				return "data:image/" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
			}
		}
	}
	return ""
}
func (b *Bridge) Paste() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	user := windows.NewLazySystemDLL("user32.dll")
	open, _, _ := user.NewProc("OpenClipboard").Call(0)
	if open == 0 {
		return errors.New("剪贴板正忙")
	}
	defer user.NewProc("CloseClipboard").Call()
	drop, _, _ := user.NewProc("GetClipboardData").Call(15)
	if drop == 0 {
		return errors.New("剪贴板中没有文件")
	}
	query := windows.NewLazySystemDLL("shell32.dll").NewProc("DragQueryFileW")
	count, _, _ := query.Call(drop, 0xffffffff, 0, 0)
	var paths []string
	for i := uintptr(0); i < count; i++ {
		n, _, _ := query.Call(drop, i, 0, 0)
		buf := make([]uint16, n+1)
		if size, _, _ := query.Call(drop, i, uintptr(unsafe.Pointer(&buf[0])), n+1); size > 0 {
			paths = append(paths, windows.UTF16ToString(buf))
		}
	}
	return b.c.Add(paths, "")
}
func (b *Bridge) show() {
	if b.release != nil {
		b.release.Stop()
		b.release = nil
	}
	if b.main != nil {
		b.main.Show()
		if b.main.IsMinimised() {
			b.main.UnMinimise()
		}
		b.main.Focus()
		return
	}
	win := b.app.Window.NewWithOptions(application.WebviewWindowOptions{Title: "MiniSend", Width: b.w, Height: b.h, MinWidth: 760, MinHeight: 520, EnableFileDrop: true, URL: "/"})
	b.main = win
	if b.x != 0 || b.y != 0 {
		win.SetPosition(b.x, b.y)
	}
	if b.max {
		win.Maximise()
	}
	win.OnWindowEvent(events.Common.WindowFilesDropped, func(e *application.WindowEvent) {
		paths := e.Context().DroppedFiles()
		key := ""
		if d := e.Context().DropTargetDetails(); d != nil && strings.HasPrefix(d.ElementID, "peer-") {
			key = strings.TrimPrefix(d.ElementID, "peer-")
		}
		if err := b.c.Add(paths, key); err != nil {
			b.c.Problem(err)
		}
	})
	win.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		if b.quitting.Load() || b.main != win {
			return
		}
		e.Cancel()
		if b.c.Snapshot().Config.Exit {
			application.InvokeAsync(b.exit)
			return
		}
		b.max = win.IsMaximised()
		if !b.max && !win.IsMinimised() {
			b.w, b.h = win.Size()
			b.x, b.y = win.Position()
		}
		win.Hide()
		if b.release != nil {
			b.release.Stop()
		}
		b.release = time.AfterFunc(5*time.Minute, func() {
			application.InvokeAsync(func() {
				if b.main == win && !win.IsVisible() {
					b.main = nil
					win.Close()
				}
			})
		})
	})
}
func (b *Bridge) openOffer(id string) {
	o := b.c.Snapshot().Offer
	if o == nil || o.ID != id {
		return
	}
	if b.popup != nil {
		b.popup.Show()
		b.popup.Focus()
		return
	}
	w := b.app.Window.NewWithOptions(application.WebviewWindowOptions{Title: "MiniSend · 接收文件", URL: "/?receive=" + id, Width: 520, Height: 460, MinWidth: 410, MinHeight: 360})
	b.popup = w
	w.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		if b.popup == w {
			b.popup = nil
			_ = b.c.Decide(id, nil, "", "")
		}
	})
}
func (b *Bridge) exit() {
	s := b.c.Snapshot()
	quit := func() {
		if !b.quitting.Swap(true) {
			b.app.Quit()
		}
	}
	if s.Send == nil && s.Receive == nil && len(s.Queue) == 0 {
		quit()
		return
	}
	d := b.app.Dialog.Question().SetTitle("退出 MiniSend").SetMessage("仍有传输任务。立即退出会取消未完成的传输，已保存的文件将保留。")
	d.AddButton("退出").OnClick(quit)
	d.AddButton("取消").SetAsDefault().OnClick(func() {})
	d.Show()
}
func (b *Bridge) observe(ctx context.Context) {

	last := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.c.Updates():
		}
		s := b.c.Snapshot()
		b.app.Event.Emit("changed", s.Version)
		id := ""
		if s.Offer != nil {
			id = s.Offer.ID
		}
		if last == id {
			continue
		}
		if last != "" {
			_ = b.ns.RemoveNotification(last)
		}
		last = id
		application.InvokeAsync(func() {
			if b.popup != nil {
				old := b.popup
				b.popup = nil
				old.Close()
			}
			if id != "" && s.Config.Notify != "toast" {
				b.openOffer(id)
			}
		})
		if id != "" && s.Config.Notify != "popup" {
			err := b.ns.SendNotification(notifications.NotificationOptions{ID: id, Title: "MiniSend · 收到文件请求", Body: fmt.Sprintf("%s · %d 个文件", s.Offer.Peer, len(s.Offer.Files))})
			if err != nil {
				application.InvokeAsync(func() { b.openOffer(id) })
			}
		}
	}
}
func main() {
	dir, err := os.UserConfigDir()
	if err != nil {
		log.Fatal(err)
	}
	if test := os.Getenv("MINISEND_CONFIG"); test != "" {
		dir = test
	} else {
		dir = filepath.Join(dir, "minisend")
	}
	c, err := desktop.New(dir)
	if err != nil {
		log.Fatal(err)
	}
	if _, err = assets.Open("ui/dist/app/index.html"); err != nil {
		log.Fatal("Missing frontend. Run app/windows/build-windows.ps1 before launching.")
	}
	web, _ := fs.Sub(assets, "ui/dist/app")
	b := &Bridge{c: c, ns: notifications.New(), w: 960, h: 640}
	ctx, stop := context.WithCancel(context.Background())
	app := application.New(application.Options{
		Name: "MiniSend",
		Icon: appIcon,
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID:               fmt.Sprintf("minisend.%x", sha256.Sum256([]byte(strings.ToLower(filepath.Clean(dir))))),
			OnSecondInstanceLaunch: func(application.SecondInstanceData) { application.InvokeAsync(b.show) },
		},
		Windows:    application.WindowsOptions{DisableQuitOnLastWindowClosed: true},
		Services:   []application.Service{application.NewService(b), application.NewService(b.ns)},
		Assets:     application.AssetOptions{Handler: application.AssetFileServerFS(web)},
		OnShutdown: func() { stop(); c.Close() },
	})
	b.app = app
	b.ns.OnNotificationResponse(func(r notifications.NotificationResult) {
		if r.Error == nil {
			application.InvokeAsync(func() { b.openOffer(r.Response.ID) })
		}
	})
	tray := app.SystemTray.New()
	tray.SetIcon(appIcon)
	tray.SetTooltip("MiniSend")
	menu := app.NewMenu()
	menu.Add("打开主窗口").OnClick(func(*application.Context) { application.InvokeAsync(b.show) })
	menu.Add("打开接收目录").OnClick(func(*application.Context) {
		p := c.Snapshot().Config.Dir
		if err := os.MkdirAll(p, 0755); err == nil {
			_ = app.Browser.OpenFile(p)
		} else {
			c.Problem(err)
		}
	})
	menu.AddSeparator()
	menu.Add("完全退出").OnClick(func(*application.Context) { application.InvokeAsync(b.exit) })
	tray.SetMenu(menu)
	tray.OnClick(func() { application.InvokeAsync(b.show) })
	b.show()
	if err = c.StartDesktop(); err != nil {
		c.Problem(err)
	}
	go b.observe(ctx)
	if err = app.Run(); err != nil {
		log.Fatal(err)
	}
}
