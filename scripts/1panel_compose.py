#!/usr/bin/env python3
"""通过 1Panel API 创建/更新/操作 xianyu-fulfillment-test 编排。

鉴权：Token = md5('1panel' + API-Key + UnixTimestamp)
依赖环境变量：
  PANEL_HOST   默认 http://127.0.0.1:11949
  PANEL_ACCESS_TOKEN  1Panel API Key（必填）
可选：
  XIANYU_TEST_IMAGE  默认 xianyu-fulfillment-test:s2
  XIANYU_TEST_PORT   默认 59190
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import secrets
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path

# ROOT 是仓库根目录。
ROOT = Path(__file__).resolve().parents[1]
# COMPOSE_FILE 是测试编排文件。
COMPOSE_FILE = ROOT / "compose.1panel-test.yml"
# PROJECT 是 1Panel 编排名。
PROJECT = "xianyu-fulfillment-test"


def panel_call(path: str, body: dict | None = None, timeout: int = 300) -> dict:
    """调用 1Panel API 并返回 JSON；失败时抛出异常。"""
    # host、api_key 来自环境。
    host = os.environ.get("PANEL_HOST", "http://127.0.0.1:11949").rstrip("/")
    api_key = os.environ.get("PANEL_ACCESS_TOKEN", "").strip()
    if not api_key:
        raise SystemExit("缺少 PANEL_ACCESS_TOKEN")
    # ts、token 是鉴权头。
    ts = str(int(time.time()))
    token = hashlib.md5(("1panel" + api_key + ts).encode()).hexdigest()
    # data 是请求体。
    data = None if body is None else json.dumps(body).encode()
    # req 是 HTTP 请求。
    req = urllib.request.Request(
        host + path,
        data=data,
        headers={
            "Content-Type": "application/json",
            "1Panel-Token": token,
            "1Panel-Timestamp": ts,
        },
        method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read().decode()
            return json.loads(raw) if raw else {}
    except urllib.error.HTTPError as err:
        detail = err.read().decode(errors="replace")
        raise SystemExit(f"1Panel API {path} 失败: {err}; {detail}") from err


def find_project() -> dict | None:
    """按名称查找编排项目。"""
    # payload 是分页查询结果。
    payload = panel_call("/api/v2/containers/compose/search", {"page": 1, "pageSize": 200})
    # items 是编排列表。
    items = payload.get("data", {}).get("items", [])
    return next((item for item in items if item.get("name") == PROJECT), None)


def build_env_text() -> str:
    """构造 .env 文本；若未提供密钥则生成测试密钥。"""
    # data_key 是测试数据密钥。
    data_key = os.environ.get("XIANYU_DATA_KEY") or secrets.token_hex(32)
    # image、port 是镜像与端口。
    image = os.environ.get("XIANYU_TEST_IMAGE", "xianyu-fulfillment-test:s2")
    port = os.environ.get("XIANYU_TEST_PORT", "59190")
    return "\n".join(
        [
            f"XIANYU_TEST_IMAGE={image}",
            f"XIANYU_DATA_KEY={data_key}",
            "XIANYU_TEST_BIND=127.0.0.1",
            f"XIANYU_TEST_PORT={port}",
            "LOG_LEVEL=info",
            "LOG_FORMAT=json",
        ]
    ) + "\n"


def cmd_upsert(_: argparse.Namespace) -> None:
    """创建或更新 1Panel 编排并确保 up。"""
    # existing 是已有编排。
    existing = find_project()
    # file_text 是 compose YAML。
    file_text = COMPOSE_FILE.read_text(encoding="utf-8")
    # env_text 是环境变量文件内容。
    env_text = build_env_text()
    if existing and existing.get("createdBy") == "1Panel":
        panel_call(
            "/api/v2/containers/compose/update",
            {
                "name": PROJECT,
                "path": existing.get("path") or existing.get("configFile"),
                "content": file_text,
                "env": env_text,
            },
        )
        panel_call(
            "/api/v2/containers/compose/operate",
            {
                "name": PROJECT,
                "operation": "up",
                "path": existing.get("path") or existing.get("configFile"),
            },
        )
    else:
        if existing:
            panel_call(
                "/api/v2/containers/compose/operate",
                {
                    "name": PROJECT,
                    "operation": "delete",
                    "path": existing.get("path") or existing.get("configFile"),
                    "withFile": True,
                },
            )
        # tested 是语法/依赖预检结果。
        tested = panel_call(
            "/api/v2/containers/compose/test",
            {"name": PROJECT, "from": "edit", "file": file_text, "env": env_text},
        )
        if tested.get("data") is not True and tested.get("code") != 200:
            raise SystemExit(f"compose test 未通过: {tested}")
        panel_call(
            "/api/v2/containers/compose",
            {"name": PROJECT, "from": "edit", "file": file_text, "env": env_text},
        )
    # final 是最终状态；创建后短时轮询，避免列表尚未刷新。
    final = None
    # attempt 是轮询次数。
    for attempt in range(10):
        final = find_project()
        if final:
            break
        time.sleep(0.5)
    if not final:
        raise SystemExit("编排已提交，但查询列表仍未出现 xianyu-fulfillment-test")
    print(json.dumps(final, ensure_ascii=False, indent=2))


def cmd_status(_: argparse.Namespace) -> None:
    """打印编排状态。"""
    # project 是当前编排。
    project = find_project()
    if not project:
        raise SystemExit("未找到编排 xianyu-fulfillment-test")
    print(json.dumps(project, ensure_ascii=False, indent=2))


def cmd_operate(args: argparse.Namespace) -> None:
    """执行 up/down/start/stop/restart/delete。"""
    # project 是当前编排。
    project = find_project()
    if not project:
        raise SystemExit("未找到编排 xianyu-fulfillment-test")
    panel_call(
        "/api/v2/containers/compose/operate",
        {
            "name": PROJECT,
            "operation": args.operation,
            "path": project.get("path") or project.get("configFile"),
            "withFile": bool(args.with_file),
        },
    )
    print("ok", args.operation)


def main() -> None:
    """CLI 入口。"""
    # parser 是参数解析器。
    parser = argparse.ArgumentParser(description="1Panel API 部署 xianyu-fulfillment-test")
    # sub 是子命令集。
    sub = parser.add_subparsers(dest="cmd", required=True)
    # p_upsert 是创建/更新子命令。
    p_upsert = sub.add_parser("upsert", help="创建或更新并启动")
    p_upsert.set_defaults(func=cmd_upsert)
    # p_status 是状态子命令。
    p_status = sub.add_parser("status", help="查看状态")
    p_status.set_defaults(func=cmd_status)
    # p_op 是操作子命令。
    p_op = sub.add_parser("operate", help="操作编排")
    p_op.add_argument("operation", choices=["up", "down", "start", "stop", "restart", "delete"])
    p_op.add_argument("--with-file", action="store_true", help="delete 时同时删文件")
    p_op.set_defaults(func=cmd_operate)
    # args 是解析结果。
    args = parser.parse_args()
    args.func(args)


if __name__ == "__main__":
    main()
