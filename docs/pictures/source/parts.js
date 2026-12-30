// Shapes the pictures of this repository share. A page loads this file after the kit.
//   HEALTH, SYNC, SERVER, DOOR                       the colour of Apple Health, Health Sync, the server and Cloudflare
//   icon 'heart'                                     Apple Health's icon
//   says('left' | 'right', x, y, 'words', { width, color })   a line of a talk on several lines, x being its left or right
//                                                    edge; returns its box, for story()
//   cell([x, y, w, h], color, dash)                  a small card on a panel that story() can light; returns its box
//   middle(x, y, 'words', font, color)               text centred on x
ICONS.heart = '<path d="M12 20C5.6 15.4 3.4 12.4 3.4 9.2a4.5 4.5 0 0 1 8.6-1.9 4.5 4.5 0 0 1 8.6 1.9c0 3.2-2.2 6.2-8.6 10.8z"/>'
const HEALTH = 'pink', SYNC = 'teal', SERVER = 'purple', DOOR = 'yellow'

function says(side, x, y, words, { width = 200, color = 'grey' } = {}) {
  const lines = wrap(words, 'text', width - 24)
  const long = Math.max(...lines.map((l) => measure(l, 'text'))), w = round(long * 1.1 + 25)
  const at = [side === 'left' ? x : x - w, y, w, 14 + lines.length * 18]
  corners.set(at.join(), 12)
  rect(...at, 12, `tint-${color}`)
  lines.forEach((l, i) => line(at[0] + (w - long) / 2, y + 20.5 + i * 18, l))
  return at
}
function cell(at, color, dash) {
  corners.set(at.join(), 9)
  rect(...at, 9, `${color ? `tint-${color}` : 'card'}${dash ? ' dash' : ''}`)
  return at
}
const middle = (x, y, words, font = 'small', color = 'quiet') => line(x, y, words, font, color, 'middle')
