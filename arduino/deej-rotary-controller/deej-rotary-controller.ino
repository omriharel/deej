// Rotary encoder and LCD controller adapted from YaMoef/deej.
#include <Wire.h>
#include <LiquidCrystal_I2C.h>
#include <RotaryEncoder.h>

const uint8_t encoderA = 8;
const uint8_t encoderB = 9;
const uint8_t buttonPin = 7;
const uint8_t displayColumns = 16;
const unsigned long debounceTime = 35;
const unsigned long fastTurnTime = 80;
const unsigned long resendInterval = 500;
const uint8_t initialVolume = 50;

const char *const channelNames[] = {
  "Master", "Music", "Browser", "Communication", "Teams", "System Sounds", "Mic"
};
const uint8_t channelCount = sizeof(channelNames) / sizeof(channelNames[0]);

LiquidCrystal_I2C display(0x27, displayColumns, 2);
RotaryEncoder encoder(encoderA, encoderB, RotaryEncoder::LatchMode::FOUR3);
uint8_t volumes[channelCount];
uint8_t selectedChannel;
bool editingVolume;
bool sampledButton = HIGH;
bool stableButton = HIGH;
unsigned long buttonChangedAt;
unsigned long lastSent;
unsigned long lastTurn;
int lastDirection;
long encoderPosition;

void renderDisplay() {
  display.setCursor(0, 0);
  display.print(editingVolume ? '>' : ' ');
  display.print(channelNames[selectedChannel]);
  for (size_t i = 1 + strlen(channelNames[selectedChannel]); i < displayColumns; ++i) {
    display.print(' ');
  }
  display.setCursor(0, 1);
  display.print(volumes[selectedChannel]);
  display.print(F("%            "));
  if (volumes[selectedChannel] < 100) display.print(' ');
  if (volumes[selectedChannel] < 10) display.print(' ');
}

void sendVolumes() {
  for (uint8_t i = 0; i < channelCount; ++i) {
    if (i > 0) Serial.print('|');
    // Round up to preserve the percentage when the desktop rounds down.
    Serial.print((1023UL * volumes[i] + 99) / 100);
  }
  Serial.println();
}

void setup() {
  pinMode(buttonPin, INPUT_PULLUP);
  for (uint8_t i = 0; i < channelCount; ++i) volumes[i] = initialVolume;
  display.init();
  display.backlight();
  renderDisplay();
  Serial.begin(9600);
  sendVolumes();
  lastSent = millis();
}

void loop() {
  const unsigned long now = millis();
  bool refreshDisplay = false;
  bool volumeChanged = false;
  encoder.tick();
  const long position = encoder.getPosition();
  if (position != encoderPosition) {
    const int direction = position > encoderPosition ? 1 : -1;
    encoderPosition = position;
    if (editingVolume) {
      const int step = direction == lastDirection && now - lastTurn < fastTurnTime ? 5 : 1;
      const uint8_t volume = constrain(int(volumes[selectedChannel]) + direction * step, 0, 100);
      volumeChanged = volumes[selectedChannel] != volume;
      volumes[selectedChannel] = volume;
    } else {
      selectedChannel = (selectedChannel + channelCount + direction) % channelCount;
    }
    lastTurn = now;
    lastDirection = direction;
    refreshDisplay = true;
  }

  const bool button = digitalRead(buttonPin);
  if (button != sampledButton) {
    sampledButton = button;
    buttonChangedAt = now;
  }
  if (button != stableButton && now - buttonChangedAt >= debounceTime) {
    stableButton = button;
    if (button == LOW) {
      editingVolume = !editingVolume;
      lastDirection = 0;
      refreshDisplay = true;
    }
  }

  if (refreshDisplay) renderDisplay();
  if (volumeChanged || now - lastSent >= resendInterval) {
    sendVolumes();
    lastSent = now;
  }
}
