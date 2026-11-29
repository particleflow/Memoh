---
name: windows-computer
description: Windows task tools expose authorized targets, task receipts and file delivery state.
---

# Connected Windows computer

`computer_targets` lists Windows targets authorized for this conversation.
`computer_task_submit` accepts a foreground Bash command or an agent instruction. An agent task requires a current model ID. The receipt identifies the task by `operation_id`.
`computer_task_get` returns task progress, saved observation history or a delivery page.
`computer_task_result` exposes the operation lifecycle, execution outcome and file delivery state. `computer_task_artifact` returns committed references to declared files or exports saved terminal text.
`computer_task_batch_get` returns item counts and the advancing item when present.
