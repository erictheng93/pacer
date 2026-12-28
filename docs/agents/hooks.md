# 用 hook 強制執行 pacer

目前只在 Claude Code 驗證過。`pacer` 必須在 `PATH` 中。

## Claude Code

加入專案的 `.claude/settings.local.json`（只影響自己）或 `.claude/settings.json`（與團隊共用）：

```json
{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash|PowerShell",
        "hooks": [
          {
            "type": "command",
            "command": "pacer",
            "args": ["hook", "--agent", "claude-code"],
            "timeout": 10
          }
        ]
      }
    ]
  }
}
```

已有 `PreToolUse` 時，將物件加進原有的陣列。要停用時移除該物件即可。

與團隊共用前請注意：沒有安裝 pacer 的人，每次執行命令都會看到 hook 錯誤訊息，但命令不會被擋下。

## 試用時看什麼

| 問題 | 查看方式 |
|---|---|
| 使用率 | `pacer stats --days 7` 的 `used pacer` 與各專案的 `ADOPTION` |
| 誤擋 | `skipped` 中的 `wrong match`；以 `python scripts/adoption.py --hook 7` 看原始命令（目前只支援 Claude Code 的紀錄） |
| 等待逾時 | `gave up waiting` 的次數與比例 |
| pacer 故障 | `let through because pacer was unavailable`，正常應為 0 |

包在自訂腳本或 `docker run` 裡的命令不會被辨識，也不會出現在統計中。
