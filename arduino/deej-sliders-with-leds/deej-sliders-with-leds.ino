#include <Adafruit_NeoPixel.h>

const uint8_t sliderPins[] = {A0, A1, A2, A3, A4};
const size_t sliderCount = sizeof(sliderPins) / sizeof(sliderPins[0]);
const uint8_t ledPin = 6;
const uint8_t ledBrightness = 40;
const int masterIndex = 0; // Use -1 for a controller without a master knob.
const bool invertSliders = false; // Match invert_sliders in config.yaml.

const int maxReading = 1023;
const int threshold = 5;
const unsigned long sampleInterval = 10;
const unsigned long resendInterval = 500;
const uint16_t greenHue = 65536UL / 3;

static_assert(masterIndex >= -1 && masterIndex < static_cast<int>(sliderCount),
              "masterIndex must be -1 or a valid slider index");

Adafruit_NeoPixel leds(sliderCount, ledPin, NEO_GRB + NEO_KHZ800);
int readings[sliderCount];
unsigned long lastSample;
unsigned long lastSent;

int volumeForReading(int reading) {
  return invertSliders ? maxReading - reading : reading;
}

void updateLeds() {
  const int limit = masterIndex >= 0 ? volumeForReading(readings[masterIndex]) : maxReading;
  for (size_t i = 0; i < sliderCount; ++i) {
    const int volume = volumeForReading(readings[i]);
    // Scale each channel into the master's color range. The master shows its own level.
    const int level = static_cast<int>(i) == masterIndex
                        ? volume
                        : (static_cast<uint32_t>(volume) * limit + maxReading / 2) / maxReading;
    const uint16_t hue = static_cast<uint32_t>(greenHue) * (maxReading - level) / maxReading;
    leds.setPixelColor(i, level == 0 ? 0 : leds.ColorHSV(hue));
  }
  leds.show();
}

void sendReadings() {
  for (size_t i = 0; i < sliderCount; ++i) {
    if (i > 0) Serial.print('|');
    Serial.print(readings[i]);
  }
  Serial.println();
}

void setup() {
  Serial.begin(9600);
  leds.begin();
  leds.setBrightness(ledBrightness);
  for (size_t i = 0; i < sliderCount; ++i) {
    pinMode(sliderPins[i], INPUT);
    readings[i] = analogRead(sliderPins[i]);
  }
  updateLeds();
  sendReadings();
  lastSent = millis();
}

void loop() {
  const unsigned long now = millis();
  if (now - lastSample < sampleInterval) return;
  lastSample = now;

  bool changed = false;
  for (size_t i = 0; i < sliderCount; ++i) {
    const int value = analogRead(sliderPins[i]);
    if (value != readings[i] &&
        (value == 0 || value == maxReading || abs(value - readings[i]) >= threshold)) {
      readings[i] = value;
      changed = true;
    }
  }
  if (changed) updateLeds();
  if (changed || now - lastSent >= resendInterval) {
    sendReadings();
    lastSent = now;
  }
}
