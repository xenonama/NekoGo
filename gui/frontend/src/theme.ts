// Theme helper: single place that maps settings.theme to the <html> class.
// Switching is instant (CSS variables flip, no reload).
export function syncThemeClass(theme: string): void {
  document.documentElement.classList.toggle('dark', theme === 'dark')
}

// Calm colored text option (Settings -> Appearance): single place mapping
// settings.coloredText to the <html> class CSS hangs off.
export function syncColoredTextClass(enabled: boolean): void {
  document.documentElement.classList.toggle('colored-text', enabled === true)
}
