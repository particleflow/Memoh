import { joinPath } from '@/components/file-manager/utils'

export function uploadSelectedFiles(
  botId: string,
  target: string,
  files: File[],
  runUploadBatch: (directories: string[], files: { path: string, file: File }[], botId: string) => Promise<{ failed: number, total: number }>,
) {
  return runUploadBatch([], files.map(file => ({ path: joinPath(target, file.name), file })), botId)
}
