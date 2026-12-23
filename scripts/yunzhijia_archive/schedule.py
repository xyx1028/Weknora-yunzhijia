#!/usr/bin/env python3
"""Run the WeKnora group sync on a macOS user LaunchAgent."""
from datetime import datetime
import getpass
import json
import os
from pathlib import Path
import plistlib
import subprocess
import sys
import urllib.request

HERE = Path(__file__).resolve().parent
LABEL = "com.kingdee.yzj-weknora-sync"
DATA = HERE.parents[1] / "data/yunzhijia_archive"
CONFIG = DATA / "schedule.json"
DOMAIN = f"gui/{os.getuid()}"
JOB = f"{DOMAIN}/{LABEL}"
PLIST = Path.home() / "Library" / "LaunchAgents" / f"{LABEL}.plist"
LOG = DATA / "sync.log"
ACCOUNT = getpass.getuser()
LAUNCHCTL = "/bin/launchctl"
SECURITY = "/usr/bin/security"


def keychain_args(operation):
    return [SECURITY, operation, "-a", ACCOUNT, "-s", LABEL]


def job_loaded():
    return subprocess.run([LAUNCHCTL, "print", JOB], capture_output=True).returncode == 0


def settings():
    config = json.loads(CONFIG.read_text(encoding="utf-8"))
    if not all(isinstance(config.get(k), str) and config[k].strip()
               for k in ("group_id", "kb_id", "base_url")):
        raise ValueError("请配置 group_id、kb_id 和 base_url")
    return config


def install():
    settings()
    PLIST.parent.mkdir(exist_ok=True)
    config = {
        "Label": LABEL,
        "ProgramArguments": ["/usr/bin/python3", "-B", str(Path(__file__).resolve()), "run"],
        "WorkingDirectory": str(HERE),
        "EnvironmentVariables": {
            "PATH": "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin",
            "PYTHONUNBUFFERED": "1",
        },
        "StartInterval": 60,
        "RunAtLoad": True,
        "StandardOutPath": str(LOG),
        "StandardErrorPath": str(LOG),
    }
    if job_loaded():
        subprocess.run([LAUNCHCTL, "bootout", JOB], check=True)
    fd = os.open(PLIST, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "wb") as f:
        plistlib.dump(config, f)
    subprocess.run([LAUNCHCTL, "bootstrap", DOMAIN, str(PLIST)], check=True)
    print("已安装，每 60 秒检查一次。")


def configure_key():
    if not sys.stdin.isatty():
        raise SystemExit("请在 Mac 的终端运行 configure-key。")
    # security prompts on the terminal when -w has no argument.
    subprocess.run([*keychain_args("add-generic-password"), "-U", "-w"], check=True)
    print("已保存到 macOS 钥匙串。")
    if job_loaded():
        # Do not interrupt sync if the interval fired at the same time.
        subprocess.run([LAUNCHCTL, "kickstart", JOB], check=True)
    else:
        install()


def scheduled_run():
    config = settings()
    key = subprocess.run(
        [*keychain_args("find-generic-password"), "-w"],
        capture_output=True, text=True, timeout=10,
    )
    if key.returncode or not key.stdout.strip():
        return 0
    try:
        with urllib.request.build_opener(urllib.request.ProxyHandler({})).open(
            config["base_url"] + "/health", timeout=5
        ):
            pass
    except OSError:
        print("WeKnora 暂不可访问，本轮跳过。")
        return 0
    print(datetime.now().isoformat(timespec="seconds") + " 开始定时同步", flush=True)
    try:
        return subprocess.run(
            ["/usr/bin/python3", "-B", str(HERE / "sync.py"), "--group-id", config["group_id"],
             "--base-url", config["base_url"], "--kb-id", config["kb_id"], "--apply"],
            env={**os.environ, "WEKNORA_API_KEY": key.stdout.strip()},
            timeout=270,
        ).returncode
    except subprocess.TimeoutExpired:
        print("同步超时，稍后重试。", flush=True)
        return 1


def status():
    key = subprocess.run(keychain_args("find-generic-password"), capture_output=True)
    print("定时任务：" + ("已加载" if job_loaded() else "未加载"))
    print("WeKnora API Key：" + ("已配置" if key.returncode == 0 else "未配置"))
    print("日志：" + str(LOG))


if __name__ == "__main__":
    actions = {"install": install, "configure-key": configure_key, "run": scheduled_run, "status": status}
    if len(sys.argv) != 2 or sys.argv[1] not in actions:
        raise SystemExit("用法：python3 schedule.py {install|configure-key|status|run}")
    raise SystemExit(actions[sys.argv[1]]())
