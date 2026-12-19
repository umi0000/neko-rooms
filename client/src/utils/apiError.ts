import axios from 'axios'

export function apiError(error: unknown): string {
  if (axios.isAxiosError(error)) {
    const message = error.response?.data
    if (typeof message === 'string' && message.trim()) return message.trim()
  }
  return error instanceof Error ? error.message : String(error)
}
