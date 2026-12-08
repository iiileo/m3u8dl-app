import { useEffect, useMemo, useState } from 'react'
import { Events, WML } from '@wailsio/runtime'
import { DownloadService } from '../bindings/m3u8dl'

type Progress = {
  status: string
  total: number
  completed: number
  percent: number
  bytes: number
  speed: string
  message: string
  outputPath: string
}

type FFmpegStatus = {
  state: string
  path: string
  platform: string
  message: string
  percent: number
}

const statusLabel: Record<string, string> = {
  idle: '空闲',
  parsing: '读取中',
  downloading: '下载中',
  merging: '导出中',
  done: '已完成',
  error: '出错',
  cancelled: '已停止',
}

const ffmpegLabel: Record<string, string> = {
  missing: '未安装',
  ready: '已就绪',
  downloading: '下载中',
  error: '异常',
}

function formatBytes(n: number) {
  if (!n) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB']
  let i = 0
  let v = n
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(i === 0 ? 0 : 1)} ${units[i]}`
}

function App() {
  const [url, setUrl] = useState('')
  const [output, setOutput] = useState('')
  const [concurrency, setConcurrency] = useState(8)
  const [running, setRunning] = useState(false)
  const [ffmpeg, setFFmpeg] = useState<FFmpegStatus>({
    state: 'missing',
    path: '',
    platform: '',
    message: '检查中…',
    percent: 0,
  })
  const [progress, setProgress] = useState<Progress>({
    status: 'idle',
    total: 0,
    completed: 0,
    percent: 0,
    bytes: 0,
    speed: '',
    message: '填入链接后点下载',
    outputPath: '',
  })

  useEffect(() => {
    DownloadService.DefaultOutput().then(setOutput).catch(console.error)

    const offProgress = Events.On('download:progress', (ev: any) => {
      const data = ev?.data as Progress
      if (!data) return
      setProgress(data)
      const busy = data.status === 'parsing' || data.status === 'downloading' || data.status === 'merging'
      setRunning(busy)
    })

    const offFFmpeg = Events.On('ffmpeg:status', (ev: any) => {
      const data = ev?.data as FFmpegStatus
      if (!data) return
      setFFmpeg(data)
    })

    DownloadService.FFmpegStatus()
      .then((status) => {
        setFFmpeg(status as FFmpegStatus)
        if ((status as FFmpegStatus).state !== 'ready') {
          return DownloadService.EnsureFFmpeg()
        }
      })
      .catch(console.error)

    WML.Reload()
    return () => {
      for (const off of [offProgress, offFFmpeg]) {
        if (typeof off === 'function') off()
        else if (off && typeof (off as any).off === 'function') (off as any).off()
      }
    }
  }, [])

  const percent = useMemo(() => Math.max(0, Math.min(100, progress.percent || 0)), [progress.percent])
  const ffmpegPct = Math.max(0, Math.min(100, ffmpeg.percent || 0))
  const active = running || progress.status === 'done' || progress.status === 'error'
  const ffmpegReady = ffmpeg.state === 'ready'
  const ffmpegBusy = ffmpeg.state === 'downloading'
  const showFFmpegAction = ffmpegBusy || ffmpeg.state === 'error' || ffmpeg.state === 'missing'

  const start = async () => {
    try {
      if (!ffmpegReady) {
        await DownloadService.EnsureFFmpeg()
        setProgress((p) => ({
          ...p,
          status: 'error',
          message: '请先等待 ffmpeg 就绪',
        }))
        return
      }
      setRunning(true)
      setProgress((p) => ({ ...p, status: 'parsing', message: '正在启动…', percent: 0, completed: 0 }))
      await DownloadService.Start({
        url: url.trim(),
        output: output.trim(),
        concurrency,
      })
    } catch (e: any) {
      setRunning(false)
      setProgress((p) => ({
        ...p,
        status: 'error',
        message: e?.message || String(e),
      }))
    }
  }

  const cancel = async () => {
    try {
      await DownloadService.Cancel()
    } catch (e) {
      console.error(e)
    }
  }

  const pickPath = async () => {
    try {
      const path = await DownloadService.PickSavePath(output)
      if (path) setOutput(path)
    } catch (e) {
      console.error(e)
    }
  }

  const openOutput = async () => {
    if (!progress.outputPath) return
    try {
      await DownloadService.OpenOutput(progress.outputPath)
    } catch (e) {
      console.error(e)
    }
  }

  const retryFFmpeg = async () => {
    try {
      await DownloadService.EnsureFFmpeg()
    } catch (e) {
      console.error(e)
    }
  }

  return (
    <main className="shell">
      <header className="top">
        <div className="brand">
          <h1 className="title">
            <span className="title-accent">m3u8</span>dl
          </h1>
          <p className="subtitle">输入链接，下载并保存为 MP4</p>
        </div>

        <div className={`ffmpeg-chip is-${ffmpeg.state}`}>
          <div className="ffmpeg-row">
            <span className="ffmpeg-tag">ffmpeg</span>
            <span className="ffmpeg-state">{ffmpegLabel[ffmpeg.state] || ffmpeg.state}</span>
            <span className="ffmpeg-msg">{ffmpeg.message}</span>
            {showFFmpegAction ? (
              ffmpegBusy ? (
                <span className="ffmpeg-pct">{ffmpegPct.toFixed(0)}%</span>
              ) : (
                <button className="text-btn" type="button" onClick={retryFFmpeg}>
                  {ffmpeg.state === 'error' ? '重试' : '安装'}
                </button>
              )
            ) : null}
          </div>
          {ffmpegBusy ? (
            <div className="ffmpeg-track" aria-hidden="true">
              <div className="ffmpeg-fill" style={{ width: `${ffmpegPct}%` }} />
            </div>
          ) : null}
        </div>
      </header>

      <section className="panel">
        <label className="field">
          <span className="field-label">链接</span>
          <div className="field-control">
            <input
              className="input"
              value={url}
              onChange={(e) => setUrl(e.target.value)}
              placeholder="粘贴 m3u8 链接"
              disabled={running}
              autoComplete="off"
              spellCheck={false}
            />
          </div>
        </label>

        <label className="field">
          <span className="field-label">保存</span>
          <div className="field-control field-split">
            <input
              className="input"
              value={output}
              onChange={(e) => setOutput(e.target.value)}
              placeholder="选择保存位置"
              disabled={running}
              autoComplete="off"
              spellCheck={false}
            />
            <button className="text-btn" type="button" onClick={pickPath} disabled={running}>
              选择
            </button>
          </div>
        </label>

        <div className="toolbar">
          <label className="concurrency">
            <span className="field-label">线程</span>
            <div className="slider-wrap">
              <input
                type="range"
                min={1}
                max={32}
                value={concurrency}
                disabled={running}
                onChange={(e) => setConcurrency(Number(e.target.value))}
              />
              <span className="concurrency-val">{concurrency}</span>
            </div>
          </label>

          <div className="actions">
            {!running ? (
              <button
                className="btn primary"
                type="button"
                onClick={start}
                disabled={!url.trim() || !ffmpegReady || ffmpegBusy}
              >
                下载
              </button>
            ) : (
              <button className="btn danger" type="button" onClick={cancel}>
                停止
              </button>
            )}
            {progress.status === 'done' && progress.outputPath ? (
              <button className="btn ghost" type="button" onClick={openOutput}>
                打开
              </button>
            ) : null}
          </div>
        </div>
      </section>

      <section className={`meter ${active ? 'is-active' : ''}`} data-status={progress.status}>
        <div className="meter-head">
          <span className="meter-status">{statusLabel[progress.status] || progress.status}</span>
          <span className="meter-msg">{progress.message}</span>
          <span className="meter-pct">{percent.toFixed(0)}%</span>
        </div>
        <div className="meter-track" aria-hidden="true">
          <div className="meter-fill" style={{ width: `${percent}%` }} />
        </div>
        <div className="meter-stats">
          <div>
            <em>进度</em>
            <strong>
              {progress.completed}/{progress.total || 0}
            </strong>
          </div>
          <div>
            <em>大小</em>
            <strong>{formatBytes(progress.bytes)}</strong>
          </div>
          <div>
            <em>网速</em>
            <strong>{progress.speed || '—'}</strong>
          </div>
        </div>
      </section>
    </main>
  )
}

export default App
