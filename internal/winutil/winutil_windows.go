package winutil

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows/registry"
)

const (
	errorAlreadyExists syscall.Errno = 183
	errorTimeout       syscall.Errno = 1460
	swRestore                        = 9
	runKeyPath                       = `Software\Microsoft\Windows\CurrentVersion\Run`
	runValueName                     = "ModelPilot"
	smtoAbortIfHung                  = 0x0002
)

var (
	kernel32                = syscall.NewLazyDLL("kernel32.dll")
	user32                  = syscall.NewLazyDLL("user32.dll")
	procCreateMutexW        = kernel32.NewProc("CreateMutexW")
	procCloseHandle         = kernel32.NewProc("CloseHandle")
	procFindWindowW         = user32.NewProc("FindWindowW")
	procShowWindow          = user32.NewProc("ShowWindow")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procSendMessageTimeoutW = user32.NewProc("SendMessageTimeoutW")
)

type SingleInstance struct {
	handle uintptr
	once   sync.Once
}

func AcquireSingleInstance(name string) (*SingleInstance, bool, error) {
	namePointer, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, false, err
	}
	handle, _, callErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(namePointer)))
	if handle == 0 {
		if callErr != syscall.Errno(0) {
			return nil, false, callErr
		}
		return nil, false, fmt.Errorf("CreateMutexW failed")
	}
	if callErr == errorAlreadyExists {
		_, _, _ = procCloseHandle.Call(handle)
		return nil, true, nil
	}
	return &SingleInstance{handle: handle}, false, nil
}

func (instance *SingleInstance) Close() error {
	if instance == nil || instance.handle == 0 {
		return nil
	}
	var closeErr error
	instance.once.Do(func() {
		result, _, callErr := procCloseHandle.Call(instance.handle)
		if result == 0 && callErr != syscall.Errno(0) {
			closeErr = callErr
		}
		instance.handle = 0
	})
	return closeErr
}

func ActivateWindow(title string, timeout time.Duration) bool {
	titlePointer, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return false
	}
	deadline := time.Now().Add(timeout)
	for {
		handle, _, _ := procFindWindowW.Call(0, uintptr(unsafe.Pointer(titlePointer)))
		if handle != 0 {
			_, _, _ = procShowWindow.Call(handle, swRestore)
			_, _, _ = procSetForegroundWindow.Call(handle)
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// WindowResponds 探测指定标题的窗口是否还在正常响应消息，
// 用于区分正常运行与卡死的僵尸实例。窗口不存在返回 false。
func WindowResponds(title string, timeout time.Duration) bool {
	titlePointer, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return false
	}
	handle, _, _ := procFindWindowW.Call(0, uintptr(unsafe.Pointer(titlePointer)))
	if handle == 0 {
		return false
	}
	var result uintptr
	ret, _, callErr := procSendMessageTimeoutW.Call(handle, 0, 0, 0, smtoAbortIfHung, uintptr(timeout.Milliseconds()), uintptr(unsafe.Pointer(&result)))
	if ret != 0 {
		return true
	}
	// WM_NULL 正常响应时返回值也是 0，仅当错误码为 ERROR_TIMEOUT 时才能判定窗口无响应
	errno, ok := callErr.(syscall.Errno)
	return !ok || errno != errorTimeout
}

// IsSelfProcess 判断进程名是否为当前程序（ModelPilot.exe）。
func IsSelfProcess(processName string) bool {
	self, err := os.Executable()
	if err != nil {
		return strings.EqualFold(processName, "ModelPilot.exe")
	}
	return strings.EqualFold(processName, filepath.Base(self))
}

func HideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}

func Open(path string) error {
	cmd := exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", path)
	HideWindow(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("打开失败: %w", err)
	}
	return nil
}

func SetAutoStart(enabled bool) error {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return fmt.Errorf("打开开机启动注册表失败: %w", err)
	}
	defer key.Close()
	if !enabled {
		if err := key.DeleteValue(runValueName); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return fmt.Errorf("清除开机启动失败: %w", err)
		}
		return nil
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if err := key.SetStringValue(runValueName, `"`+executable+`"`); err != nil {
		return fmt.Errorf("设置开机启动失败: %w", err)
	}
	return nil
}

func AutoStartEnabled() (bool, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE)
	if err != nil {
		return false, err
	}
	defer key.Close()
	if _, _, err := key.GetStringValue(runValueName); err == nil {
		return true, nil
	} else if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	} else {
		return false, err
	}
}
