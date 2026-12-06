// factorybridge 是 Factory Bridge 边缘网关的单一可执行文件，Windows 与 Linux 共用一套子命令。
//
// 用法：
//
//	factorybridge [命令] [参数]
//
// 不带命令时等同于 run，保持与旧启动脚本兼容。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/factorybridge/iotconnector/gateway-go/internal/scriptworker"
	"github.com/factorybridge/iotconnector/gateway-go/internal/version"
)

// 退出码约定（H1）：脚本和服务管理器据此判断失败类别。
const (
	exitOK     = 0
	exitError  = 1 // 运行期错误
	exitUsage  = 2 // 命令或参数错误
	exitConfig = 3 // 配置或数据文件错误
)

type command struct {
	name    string
	summary string
	run     func(args []string, stdout, stderr io.Writer) int
}

var commands = map[string]command{}

func register(c command) { commands[c.name] = c }

func init() {
	register(command{name: "run", summary: "前台运行网关", run: cmdRun})
	register(command{name: "migrate", summary: "把旧 JSON/JSONL 状态文件导入 gateway.db（run 首次启动也会自动执行）", run: cmdMigrate})
	register(command{name: "service", summary: "安装/卸载/启停系统服务（Windows 服务或 systemd）", run: cmdService})
	register(command{name: "config", summary: "查看与导出 gateway.db 中保存的配置版本（list/export）", run: cmdConfig})
	register(command{name: "user", summary: "管理用户（create/list/passwd/role/unlock/disable/enable/delete）", run: cmdUser})
	register(command{name: "mcp", summary: "启动本地 stdio ↔ 网关 /mcp 的 MCP 协议桥接（供桌面 AI Agent 调用）", run: cmdMCP})
	register(command{name: "doctor", summary: "现场环境与运行前自检（目录权限、加密密钥、SQLite 完整性、TLS 证书与端口）", run: cmdDoctor})
	register(command{name: "backup", summary: "在线热备份数据目录（SQLite VACUUM INTO + 配置 + 密钥 + TLS + SHA256SUMS）", run: cmdBackup})
	register(command{name: "restore", summary: "校验 SHA256SUMS 并从备份归档恢复数据目录", run: cmdRestore})
	register(command{name: "healthcheck", summary: "探测 /api/health 健康状态（供容器 HEALTHCHECK 或脚本使用）", run: cmdHealthcheck})
	register(command{name: "version", summary: "显示版本、提交号与构建时间", run: cmdVersion})
	register(command{name: "help", summary: "显示帮助", run: cmdHelp})
}

func main() {
	// 脚本隔离子进程复用同一可执行文件，必须在解析命令前分流。
	if os.Getenv("GATEWAY_GO_SCRIPT_WORKER") == "1" {
		if err := scriptworker.Run(); err != nil {
			os.Exit(exitError)
		}
		return
	}
	os.Exit(dispatch(os.Args[1:], os.Stdout, os.Stderr))
}

func dispatch(args []string, stdout, stderr io.Writer) int {
	name := "run"
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "-help") {
		name, args = "help", args[1:]
	} else if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	}
	c, ok := commands[name]
	if !ok {
		fmt.Fprintf(stderr, "未知命令 %q\n\n", name)
		printUsage(stderr)
		return exitUsage
	}
	return c.run(args, stdout, stderr)
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "用法：factorybridge <命令> [参数]")
	fmt.Fprintln(w, "\n命令：")
	names := make([]string, 0, len(commands))
	for name := range commands {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Fprintf(w, "  %-10s %s\n", name, commands[name].summary)
	}
	fmt.Fprintln(w, "\n各命令的参数：factorybridge <命令> -h")
}

func cmdHelp(_ []string, stdout, _ io.Writer) int {
	printUsage(stdout)
	return exitOK
}

func cmdVersion(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "以 JSON 输出")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	info := version.Info()
	if *asJSON {
		_ = json.NewEncoder(stdout).Encode(info)
		return exitOK
	}
	fmt.Fprintf(stdout, "factorybridge %s", info["version"])
	if info["commit"] != "" {
		fmt.Fprintf(stdout, " (%s)", info["commit"])
	}
	fmt.Fprintf(stdout, "\n%s %s", info["go"], info["platform"])
	if info["buildTime"] != "" {
		fmt.Fprintf(stdout, " · built %s", info["buildTime"])
	}
	fmt.Fprintln(stdout)
	return exitOK
}

// runOptions 是 run 的参数。优先级：命令行 > 环境变量 > 默认值。
type runOptions struct {
	tlsCert   string
	tlsKey    string
	allowCIDR string
	dataDir   string
	webDir    string
	host      string
	port      int
	logLevel  slog.Level
	logFile   string
	dev       bool
	devNoAuth bool
	devPass   string
}

func cmdRun(args []string, _ io.Writer, stderr io.Writer) int {
	// 先读配置文件：其中的值作为各 flag 的默认值（优先级：命令行 > 环境变量 > 配置文件 > 默认值）。
	if err := settings.loadConfigFile(configFilePath(args)); err != nil {
		fmt.Fprintln(stderr, err)
		return exitConfig
	}
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.String("config", "", "运行参数配置文件（YAML）；环境变量 FB_CONFIG")
	dataDir := fs.String("data-dir", setting("dataDir", defaultDataDir()), "数据目录（config.json、gateway.db 等）；环境变量 FB_DATA_DIR")
	port := fs.Int("port", settingInt("port", 18080), "HTTP 端口；环境变量 FB_PORT")
	logLevel := fs.String("log-level", setting("logLevel", "info"), "日志级别 debug|info|warn|error；环境变量 FB_LOG_LEVEL")
	logFile := fs.String("log-file", setting("logFile", os.Getenv("FB_LOG_FILE")), "轮转日志文件路径（Windows 服务模式下默认写入 <dataDir>/logs/gateway.log）；环境变量 FB_LOG_FILE")
	webDir := fs.String("web-dir", setting("webDir", defaultWebDir()), "控制台静态文件目录（含 index.html）；留空则只提供 API")
	tlsCert := fs.String("tls-cert", setting("tlsCert", ""), "TLS 证书（PEM）；监听非回环地址时未指定则生成自签名证书")
	tlsKey := fs.String("tls-key", setting("tlsKey", ""), "TLS 私钥（PEM）")
	allowCIDR := fs.String("allow-cidr", setting("allowCIDRs", ""), "允许访问的客户端网段，逗号分隔，如 10.0.0.0/8,192.168.1.20；回环地址始终允许")
	host := fs.String("host", setting("host", "127.0.0.1"), "监听地址；开发模式强制 127.0.0.1；环境变量 FB_HOST")
	dev := fs.Bool("dev", parseBool(setting("dev", ""), false), "开发模式：建开发账号、放行 localhost 来源、仅限回环地址")
	devNoAuth := fs.Bool("dev-no-auth", false, "开发模式下跳过登录，所有请求按 admin 处理（隐含 --dev）")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	if *devNoAuth {
		*dev = true
	}
	if *dev {
		if !isLoopback(*host) {
			fmt.Fprintf(stderr, "开发模式只能监听回环地址，拒绝绑定 %s\n", *host)
			return exitUsage
		}
		if runningAsService() {
			fmt.Fprintln(stderr, "以服务方式运行时禁止进入开发模式")
			return exitUsage
		}
	}
	if *port < 1 || *port > 65535 {
		fmt.Fprintf(stderr, "无效端口 %d\n", *port)
		return exitUsage
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(*logLevel)); err != nil {
		fmt.Fprintf(stderr, "无效日志级别 %q\n", *logLevel)
		return exitUsage
	}
	if _, err := parseCIDRs(*allowCIDR); err != nil {
		fmt.Fprintf(stderr, "--allow-cidr: %v\n", err)
		return exitUsage
	}
	if resolved, err := dataDirFlag(fs, *dataDir, stderr); err != nil {
		fmt.Fprintln(stderr, err)
		return exitConfig
	} else {
		*dataDir = resolved
	}
	opts := runOptions{tlsCert: *tlsCert, tlsKey: *tlsKey, allowCIDR: *allowCIDR, dataDir: *dataDir, webDir: *webDir, host: *host, port: *port, logLevel: level, logFile: *logFile,
		dev: *dev, devNoAuth: *devNoAuth, devPass: os.Getenv("FB_DEV_PASSWORD")}
	if runningUnderSCM() {
		// 由 Windows 服务管理器启动。单服务进程（SERVICE_WIN32_OWN_PROCESS）中 svc.Run 不按名称分派，
		// 同机多实例各自是独立进程，所以这里的名称只用于事件日志，不影响用哪个服务名安装。
		return runAsWindowsService(serviceNameFromArgs(), func(ctx context.Context) int { return runGatewayContext(ctx, opts) })
	}
	return runGateway(opts)
}

// parseFlags 解析参数；返回 done=true 时调用方应直接以 code 退出（-h 或参数错误）。
func parseFlags(fs *flag.FlagSet, args []string) (int, bool) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK, true
		}
		return exitUsage, true
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(fs.Output(), "多余的参数：%s\n", strings.Join(fs.Args(), " "))
		return exitUsage, true
	}
	return 0, false
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// runningAsService 判断是否由服务管理器启动。Linux systemd 设置 INVOCATION_ID；
// Windows 服务由 H3 的 service 子命令注入 FB_SERVICE=1（WinSW/SCM 不提供可靠标记）。
func runningAsService() bool {
	return os.Getenv("INVOCATION_ID") != "" || os.Getenv("FB_SERVICE") == "1" || runningUnderSCM()
}

// defaultWebDir 依次查找：可执行文件旁的 web/（发布包布局）、仓库内的控制台构建产物（开发布局）。
func defaultWebDir() string {
	candidates := []string{}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "web"))
	}
	candidates = append(candidates, filepath.Join("apps", "console", "dist"), filepath.Join("..", "console", "dist"))
	for _, dir := range candidates {
		if _, err := os.Stat(filepath.Join(dir, "index.html")); err == nil {
			return dir
		}
	}
	return ""
}

// serviceNameFromArgs 返回 SCM 中的服务名。svc.Run 在单服务进程中不校验名称，这里用默认名即可。
func serviceNameFromArgs() string { return defaultServiceName }
