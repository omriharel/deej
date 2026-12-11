// Based on 3DASSS/deej's hardware-side noise filter.
// Each line uses the same protocol as the standard deej sketch.
const uint8_t sliderPins[] = {A0, A1, A2, A3, A4};
const size_t sliderCount = sizeof(sliderPins) / sizeof(sliderPins[0]);
const int threshold = 5;
const unsigned long sampleInterval = 10;
const unsigned long resendInterval = 500;
int readings[sliderCount];
unsigned long lastSample;
unsigned long lastSent;

void sendReadings() {
  for (size_t i = 0; i < sliderCount; ++i) {
    if (i > 0) Serial.print('|');
    Serial.print(readings[i]);
  }
  Serial.println();
}

void setup() {
  Serial.begin(9600);
  for (size_t i = 0; i < sliderCount; ++i) {
    pinMode(sliderPins[i], INPUT);
    readings[i] = analogRead(sliderPins[i]);
  }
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
        (value == 0 || value == 1023 || abs(value - readings[i]) >= threshold)) {
      readings[i] = value;
      changed = true;
    }
  }
  if (changed || now - lastSent >= resendInterval) {
    sendReadings();
    lastSent = now;
  }
}
