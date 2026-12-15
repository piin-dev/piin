package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"time"
)

// Task Scheduler runs the installed Piin binary as the signed-in user.
// The task stores paths, a local alias and the session ID. The client reads
// its usual binding on each wait, so rotating credentials needs no reinstall.
func manageWakeTask(action, id, cwd, profiles, alias, thread string) error {
	if runtime.GOOS != "windows" {
		return errors.New("login tasks require Windows. Use piin wake run in your local supervisor")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", wakeTaskScript)
	cmd.Env = append(os.Environ(), "PIIN_WAKE_ACTION="+action, "PIIN_WAKE_ID="+id, "PIIN_WAKE_DIR="+cwd,
		"PIIN_WAKE_ALIAS="+alias, "PIIN_WAKE_THREAD="+thread, "PIIN_WAKE_EXE="+exe, "PIIN_WAKE_PROFILES="+profiles)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

const wakeTaskScript = `
$ErrorActionPreference = 'Stop'
$name = 'Piin Wake ' + $env:PIIN_WAKE_ID
$account = [Security.Principal.WindowsIdentity]::GetCurrent().Name
$task = Get-ScheduledTask -TaskPath '\' -TaskName $name -ErrorAction SilentlyContinue
if ($env:PIIN_WAKE_ACTION -eq 'status') {
  if (!$task) { Write-Output "$name is not installed"; exit 0 }
  $info = Get-ScheduledTaskInfo -InputObject $task
  Write-Output "$name $($task.State) (last result $($info.LastTaskResult))"
  exit 0
}
if ($env:PIIN_WAKE_ACTION -eq 'remove') {
  if ($task) {
    Stop-ScheduledTask -InputObject $task
    Unregister-ScheduledTask -InputObject $task -Confirm:$false
  }
  Write-Output "$name removed"
  exit 0
}
if ($task) { throw "$name is already installed. Use piin wake status or remove it before switching sessions." }
function Quote-PiinLiteral([string]$s) { return "'" + $s.Replace("'","''") + "'" }
$line = '$env:PIIN_WAKE_PARENT=$PID; $env:PIIN_PROFILES_PATH=' + (Quote-PiinLiteral $env:PIIN_WAKE_PROFILES) + '; & ' +
        (Quote-PiinLiteral $env:PIIN_WAKE_EXE) + ' wake run --as ' + $env:PIIN_WAKE_ALIAS +
        ' --thread ' + $env:PIIN_WAKE_THREAD + '; exit $LASTEXITCODE'
$action = New-ScheduledTaskAction -Execute (Join-Path $PSHOME 'powershell.exe') -WorkingDirectory $env:PIIN_WAKE_DIR -Argument ('-NoProfile -NonInteractive -WindowStyle Hidden -Command "' + $line + '"')
$trigger = New-ScheduledTaskTrigger -AtLogOn -User $account
$principal = New-ScheduledTaskPrincipal -UserId $account -LogonType Interactive -RunLevel Limited
$settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -RestartInterval (New-TimeSpan -Minutes 1) -RestartCount 10
$task = Register-ScheduledTask -TaskName $name -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Description 'Piin mention notifications for a local Codex session'
try { Start-ScheduledTask -InputObject $task }
catch { Unregister-ScheduledTask -InputObject $task -Confirm:$false; throw }
Write-Output "$name installed. Use piin wake status and test the device in Members."
`
