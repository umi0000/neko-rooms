export function roomNameRule(name: string): string | boolean {
  if (!name) return true
  if (name.length < 2) return 'Use at least two characters.'
  if (!/^[a-zA-Z0-9]/.test(name)) return 'Start with a letter or number.'
  return /^[a-zA-Z0-9_.-]+$/.test(name) || 'Use only letters, numbers, underscores, periods and hyphens.'
}
